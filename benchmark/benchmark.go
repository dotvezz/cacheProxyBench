package benchmark

import (
	"errors"
	"flag"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"time"

	"github.com/dotvezz/cacheProxyBench/profiles"
	"github.com/dotvezz/cacheProxyBench/requests"
	"github.com/dotvezz/cacheProxyBench/throttle"
)

var (
	ErrNilResponse = errors.New("nil response")

	host = flag.String("host", "http://127.0.0.1:8080", "host:port")
)

func runTrack(wg *sync.WaitGroup, track profiles.Track, startTime time.Time, clients *requests.ClientPool, timeline *Timeline, cancelCh <-chan struct{}) {
	stopAfterN := track.PlannedRequestCount()
	countStarted := 0
	ticker := time.NewTicker(time.Second / time.Duration(track.RPS))
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if countStarted >= stopAfterN {
				return
			}
			countStarted++
			uri := *host + track.NextPath()
			speed := track.NextSpeed()
			go doRequest(wg, uri, speed, startTime, clients.Get(speed), timeline, cancelCh)
		case <-time.After(track.To - track.From):
			return
		case <-cancelCh:
			return
		}
	}
}

func doRequest(wg *sync.WaitGroup, uri string, speed throttle.Speed, startTime time.Time, client *http.Client, timeline *Timeline, cancelCh <-chan struct{}) {
	func() {
		req := requests.Get(http.MethodGet, uri)
		defer func() {
			wg.Done()
			requests.Put(req)
		}()
		result := Result{}

		trace := &httptrace.ClientTrace{
			WroteRequest: func(info httptrace.WroteRequestInfo) {
				result.Sent = time.Since(startTime)
			},
			GotFirstResponseByte: func() {
				result.FirstByte = time.Since(startTime)
			},
		}
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
		resp, err := client.Do(req)

		if err != nil {
			result.Error = err
		} else if resp == nil {
			result.Error = ErrNilResponse
		}

		if resp != nil {
			_, copyErr := throttle.CopyDiscard(resp.Body, speed, cancelCh)
			_ = resp.Body.Close()
			if copyErr != nil && result.Error == nil {
				result.Error = copyErr
			}

			result.Hit = isHit(resp)
			result.Collapsed = isCollapsed(resp)
		}

		result.Completed = time.Since(startTime)
		timeline.Append(result)
	}()
}

func isHit(resp *http.Response) bool {
	cs := resp.Header["Cache-Status"]
	if len(cs) > 0 && cs[0] != "" {
		csParts := strings.Split(cs[0], ";")
		for i := range csParts {
			if strings.TrimSpace(csParts[i]) == "hit" {
				return true
			}
		}
	}

	// TODO: Other response headers as needed
	return false
}

func isCollapsed(resp *http.Response) bool {
	cs := resp.Header["Cache-Status"]
	if len(cs) > 0 && cs[0] != "" {
		csParts := strings.Split(cs[0], ";")
		for i := range csParts {
			if strings.TrimSpace(csParts[i]) == "collapsed" {
				return true
			}
		}
	}

	// TODO: Other response headers as needed
	return false
}
