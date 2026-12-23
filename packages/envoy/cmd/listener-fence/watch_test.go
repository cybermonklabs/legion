package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// A weaker watcher that accepts a terminal phase, a lastState, a different ID,
// EOF, or NotFound alone would produce a receipt in one of these HTTP controls.
func TestTheFenceNeedsTheWatchedPublisherTransition(t *testing.T) {
	for _, tc := range []struct{ name string; succeeds bool }{
		{"graceful", true}, {"force", false}, {"podgc-phase-only", false},
		{"expired", false}, {"replacement", false}, {"partial", false}, {"unknown-id", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			running := `"containerStatuses":[{"name":"listener","containerID":"containerd://new","state":{"running":{}}}]`
			if tc.name == "unknown-id" { running = `"containerStatuses":[{"name":"listener","state":{"running":{}}}]` }
			gone := make(chan struct{})
			deleted := make(chan struct{})
			var once sync.Once
			write := func(w http.ResponseWriter, kind, rv, uid, attrs, phase, status string) {
				w.Write([]byte(fmt.Sprintf(`{"type":%q,"object":{"metadata":{"namespace":"disposable","name":"one","uid":%q,"resourceVersion":%q%s},"spec":{"serviceAccountName":"listener","containers":[{"name":"listener"}],"initContainers":[{"name":"sidecar"}]},"status":{"phase":%q,%s}}}`+"\n",kind,uid,rv,attrs,phase,status)))
				w.(http.Flusher).Flush()
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer fixture-kube-token" { http.Error(w, "no exact credential", 403); return }
				switch {
				case r.URL.Query().Get("watch") == "true":
					if r.URL.Query().Get("fieldSelector") != "metadata.name=one" || r.URL.Query().Get("resourceVersion") != "10" || r.URL.Query().Get("sendInitialEvents") != "true" { http.Error(w,"wrong watch",400); return }
					write(w,"ADDED","10","uid", "","Running",running)
					fmt.Fprintln(w, `{"type":"BOOKMARK","object":{"metadata":{"resourceVersion":"12","annotations":{"k8s.io/initial-events-end":"true"}}}}`)
					w.(http.Flusher).Flush()
					select { case <-deleted: case <-r.Context().Done(): return }
					deleting := `,"deletionTimestamp":"2000-01-01T00:00:00Z","deletionGracePeriodSeconds":30`
					write(w,"MODIFIED","13","uid",deleting,"Running",running)
					terminal := `"containerStatuses":[{"name":"listener","containerID":"containerd://new","state":{"terminated":{"containerID":"containerd://new"}}}],"initContainerStatuses":[{"name":"sidecar","containerID":"containerd://side","state":{"terminated":{"containerID":"containerd://side"}}}]`
					switch tc.name {
					case "expired": fmt.Fprintln(w,`{"type":"ERROR","object":{"code":410,"reason":"Expired"}}`); return
					case "force": write(w,"DELETED","14","uid", "","Running",running); return
					case "replacement": write(w,"ADDED","14","replacement", "","Running",running); return
					case "podgc-phase-only": terminal = `"containerStatuses":[{"name":"listener","containerID":"containerd://new","state":{"terminated":{"containerID":"containerd://old"}}}],"initContainerStatuses":[{"name":"sidecar","containerID":"containerd://side","state":{"terminated":{"containerID":"containerd://side"}}}]`
					case "partial": terminal = `"containerStatuses":[{"name":"listener","containerID":"containerd://new","state":{"terminated":{"containerID":"containerd://new"}}}]`
					}
					write(w,"MODIFIED","14","uid",deleting,"Failed",terminal)
					close(gone)
					write(w,"DELETED","15","uid",deleting,"Failed",terminal)
					<-r.Context().Done()
				case r.Method == http.MethodDelete:
					var d struct { Grace int `json:"gracePeriodSeconds"`; Preconditions struct{ UID, ResourceVersion string } }
					if err := json.NewDecoder(r.Body).Decode(&d); err != nil || d.Grace != 30 || d.Preconditions.UID != "uid" || d.Preconditions.ResourceVersion != "10" { http.Error(w,"wrong delete",400); return }
					once.Do(func(){close(deleted)})
					fmt.Fprintln(w, `{"kind":"Pod","metadata":{"namespace":"disposable","name":"one","uid":"uid","resourceVersion":"13","deletionTimestamp":"2000-01-01T00:00:00Z","deletionGracePeriodSeconds":30}}`)
				default:
					select {
					case <-gone: w.WriteHeader(404); fmt.Fprintln(w, `{"kind":"Status","reason":"NotFound","code":404,"details":{"name":"one","kind":"pods"}}`)
					default: fmt.Fprintln(w, `{"metadata":{"namespace":"disposable","name":"one","uid":"uid","resourceVersion":"10"},"spec":{"serviceAccountName":"listener"}}`)
					}
				}
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			pod := oauthwire.DeliveryFenceTarget{Issuer:"fixture", Namespace:"disposable", Name:"one", UID:"uid", Account:"system:serviceaccount:disposable:listener", Container:"listener"}
			receipt, err := (podAPI{server.URL, server.Client(), func() (string,error) { return "fixture-kube-token", nil }}).stop(ctx,pod,30)
			if tc.succeeds {
				if err != nil || receipt.Terminal.ResourceVersion != "14" || receipt.Deleted.ResourceVersion != "15" || receipt.RunningID != "containerd://new" { t.Fatalf("receipt = %+v, error = %v",receipt,err) }
			} else if err == nil { t.Fatalf("%s produced stop receipt: %+v",tc.name,receipt) }
		})
	}
}
