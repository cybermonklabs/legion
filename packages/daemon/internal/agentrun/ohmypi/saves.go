package ohmypi

import (
	"cmp"
	"encoding/json"
	"fmt"
)

const savesNotice = "_omp/session/persistence"

func (o *OhMyPi) readSaves(params json.RawMessage) {
	var saves struct {
		Session string `json:"sessionId"`
		Failed  bool   `json:"failed"`
		Code    string `json:"error"`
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
	o.unsaved[saves.Session] = fmt.Errorf("the session store of Oh My Pi refused a write (%s)", cmp.Or(saves.Code, "no code"))
}

// Unsaved is why Oh My Pi cannot save the conversation, or nil. Oh My Pi says it once when the store first refuses a
// write, and once more when the store holds each row again. Releases before 19.9.0-sami release 6 never say it.
func (o *OhMyPi) Unsaved() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.unsaved[o.id]
}
