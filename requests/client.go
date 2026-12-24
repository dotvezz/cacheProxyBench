package requests

import (
	"context"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/dotvezz/cacheProxyBench/throttle"
)

const (
	minSocketBuf = 4 * 1024
	maxSocketBuf = 64 * 1024
)

func NewClient() *http.Client {
	return NewClientForSpeed(0)
}

func NewClientForSpeed(speed throttle.Speed) *http.Client {
	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
	}

	baseTransport, ok := http.DefaultTransport.(*http.Transport)
	var transport *http.Transport
	if ok {
		transport = baseTransport.Clone()
	} else {
		transport = &http.Transport{}
	}

	transport.MaxIdleConns = 2048
	transport.MaxIdleConnsPerHost = 1024
	transport.ResponseHeaderTimeout = 5 * time.Second

	if speed > 0 {
		bufSize := socketBufferForSpeed(speed)
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			if tcpConn, ok := conn.(*net.TCPConn); ok {
				_ = tcpConn.SetReadBuffer(bufSize)
				_ = tcpConn.SetWriteBuffer(bufSize)
			}
			return conn, nil
		}
	} else {
		transport.DialContext = dialer.DialContext
	}

	return &http.Client{
		Transport: transport,
		// TODO: Flag/config for timeout
		Timeout: 30 * time.Second,
	}
}

func socketBufferForSpeed(speed throttle.Speed) int {
	// Size TCP buffer to ~50ms of bandwidth-delay window so slow readers backpressure the proxy.
	buf := int(speed.BytesPerSecond() / 20)
	if buf < minSocketBuf {
		return minSocketBuf
	}
	if buf > maxSocketBuf {
		return maxSocketBuf
	}
	return buf
}

// ClientPool caches HTTP clients keyed by throttle.Speed so keep-alive connections
// share consistent socket buffer sizing per simulated client speed.
type ClientPool struct {
	mu      sync.RWMutex
	clients map[throttle.Speed]*http.Client
}

func NewClientPool() *ClientPool {
	return &ClientPool{
		clients: make(map[throttle.Speed]*http.Client),
	}
}

func (p *ClientPool) Get(speed throttle.Speed) *http.Client {
	if speed < 0 {
		speed = 0
	}

	p.mu.RLock()
	c, ok := p.clients[speed]
	p.mu.RUnlock()
	if ok {
		return c
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok = p.clients[speed]; ok {
		return c
	}
	c = NewClientForSpeed(speed)
	p.clients[speed] = c
	return c
}
