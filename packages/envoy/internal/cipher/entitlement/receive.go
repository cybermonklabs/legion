package entitlement

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// receiveLimit is the most of a push the receiver reads: one Reports activity is a few kilobytes.
const receiveLimit = 1 << 20

// Receive is the Reports API push receiver. A push whose X-Goog-Channel-Token is not the
// channel token is 403 and reads nothing; a channel's sync message is 200. For any other push it
// reads every parameter of the activity's events, the value and each multiValue, queues each
// roster group named there for a reread, and answers 200: the reread runs after the answer, so
// Google's delivery does not wait on Cloud Identity.
func (v *View) Receive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Goog-Channel-Token")
	if v.cfg.ChannelToken == "" || subtle.ConstantTimeCompare([]byte(token), []byte(v.cfg.ChannelToken)) != 1 {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Header.Get("X-Goog-Resource-State") == "sync" {
		w.WriteHeader(http.StatusOK)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, receiveLimit))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	var activity struct {
		Events []struct {
			Parameters []struct {
				Value      string   `json:"value"`
				MultiValue []string `json:"multiValue"`
			} `json:"parameters"`
		} `json:"events"`
	}
	if err != nil || json.Unmarshal(body, &activity) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	for _, event := range activity.Events {
		for _, parameter := range event.Parameters {
			for _, value := range append([]string{parameter.Value}, parameter.MultiValue...) {
				group := record.CanonicalLogin(value)
				if _, ok := v.endAttributes[group]; ok {
					v.queue(group)
				}
			}
		}
	}
	w.WriteHeader(http.StatusOK)
}

// queue puts group behind the groups the reread loop has not taken, unless it is among them.
func (v *View) queue(group string) {
	v.mu.Lock()
	if !slices.Contains(v.pending, group) {
		v.pending = append(v.pending, group)
	}
	v.mu.Unlock()
	select {
	case v.wake <- struct{}{}:
	default:
	}
}

// rereadLoop reads each queued group again, one after another in the order the pushes named them,
// and tells the other broker processes to read it, until ctx ends. A group a push names while its
// read is under way is queued again, since that read may have started before the change.
func (v *View) rereadLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-v.wake:
		}
		for ctx.Err() == nil {
			v.mu.Lock()
			if len(v.pending) == 0 {
				v.mu.Unlock()
				break
			}
			group := v.pending[0]
			v.pending = v.pending[1:]
			v.mu.Unlock()
			v.reread(ctx, group, causeNotification)
			if v.cfg.Notify == nil {
				continue
			}
			notifyCtx, cancel := v.clock.WithTimeout(ctx, callTimeout)
			if err := v.cfg.Notify(notifyCtx, group); err != nil {
				v.log.Warn("entitlement reread fan-out", "group", group, "result", err.Error())
			}
			cancel()
		}
	}
}
