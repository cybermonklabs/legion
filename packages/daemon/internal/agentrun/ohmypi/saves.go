package ohmypi

import (
	"cmp"
	"encoding/json"
	"fmt"
	"time"
)

const savesNotice = "_omp/session/persistence"

type unsaved struct {
	why   error
	since time.Time
}

func (o *OhMyPi) readSaves(params json.RawMessage) {
	var saves struct {
		Session string `json:"sessionId"`
		Failed  bool   `json:"failed"`
		Code    string `json:"error"`
		Since   int64  `json:"since"`
	}
	if json.Unmarshal(params, &saves) != nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !saves.Failed {
		delete(o.unsaved, saves.Session)
		return
	}
	refused := unsaved{why: fmt.Errorf("the session store of Oh My Pi refused a write (%s)", cmp.Or(saves.Code, "no code"))}
	if saves.Since != 0 {
		refused.since = time.UnixMilli(saves.Since)
	}
	o.unsaved[saves.Session] = refused
}

// Unsaved is why Oh My Pi cannot save the conversation, or nil, and since when, zero where Oh My Pi does not say.
// Oh My Pi says it once when the store first refuses a write, and once more when the store holds each row again. From
// 19.9.0-sami release 8 on, the time is that of the write: the client of the store can try for most of a minute before
// it gives a write up. Releases before 19.9.0-sami release 6 never say any of it.
func (o *OhMyPi) Unsaved() (since time.Time, why error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	refused := o.unsaved[o.id]
	return refused.since, refused.why
}
