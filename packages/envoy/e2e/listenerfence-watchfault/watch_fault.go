// Copy only into the private fencer fixture build. The operator binary does not
// contain this transport, setting, or fault path.
package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
)

func fixtureWatchFault(next http.RoundTripper) http.RoundTripper {
	return fixtureWatchTransport{next:next, mode:os.Getenv("FENCE_FIXTURE_WATCH_FAULT")}
}

type fixtureWatchTransport struct { next http.RoundTripper; mode string }

func (s fixtureWatchTransport) RoundTrip(req *http.Request) (*http.Response,error) {
	resp,err := s.next.RoundTrip(req)
	if err!=nil || resp.StatusCode!=200 || req.URL.Query().Get("watch")!="true" || (s.mode!="expired" && s.mode!="phase-only") { return resp,err }
	upstream := resp.Body
	r,w := io.Pipe()
	resp.Body = r
	resp.ContentLength = -1
	go func(){
		defer upstream.Close()
		defer w.Close()
		dec,enc := json.NewDecoder(upstream),json.NewEncoder(w)
		injected := false
		for {
			var event watchEvent
			if err := dec.Decode(&event); err!=nil { w.CloseWithError(err); return }
			if enc.Encode(event)!=nil { return }
			if injected || event.Type!="MODIFIED" { continue }
			var pod map[string]any
			if json.Unmarshal(event.Object,&pod)!=nil { continue }
			meta,_ := pod["metadata"].(map[string]any)
			if meta["deletionTimestamp"]==nil { continue }
			injected = true
			if s.mode == "expired" {
				_ = enc.Encode(watchEvent{Type:"ERROR",Object:json.RawMessage(`{"kind":"Status","apiVersion":"v1","code":410,"reason":"Expired"}`)})
				return
			}
			// The real Running observation and the real graceful DELETE were
			// forwarded. Simulate a garbage-collector phase-only write with a
			// stale terminated entry, not a new observation from the kubelet.
			status,_ := pod["status"].(map[string]any)
			status["phase"] = "Failed"
			for _, field := range []string{"containerStatuses","initContainerStatuses","ephemeralContainerStatuses"} {
				entries,_ := status[field].([]any)
				for _, entry := range entries {
					container,_ := entry.(map[string]any)
					container["state"] = map[string]any{"terminated":map[string]any{"containerID":"containerd://carried-over-prior-container"}}
				}
			}
			event.Object,_ = json.Marshal(pod)
			if enc.Encode(event)!=nil { return }
		}
	}()
	return resp,nil
}
