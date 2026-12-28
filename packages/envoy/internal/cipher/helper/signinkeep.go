//go:build linux

package helper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

const SignInBoxesNamed = "the record of the boxes this helper enrolled under a person's sign-in (beside the session records, their file name with .signin-boxes after it)"

func SignInBoxesPath(statePath string) string {
	return statePath + ".signin-boxes"
}

func (b *Broker) keepSignIns(ctx context.Context) {
	every := b.signInKeepEvery
	if every <= 0 {
		every = cipherclient.SignInAskEvery
	}
	ticks := clock.NewTicker(b.clock(), every, false)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
			ticks.Took()
			if b.signInNeeded(time.Now()) {
				if _, err := b.SignIns.Current(ctx); err != nil && ctx.Err() == nil {
					b.logger().Warn("the helper could not trade the sign-in on this box to keep its launcher credential live; it asks again at the next tick", "error", b.URL.Error(err))
				}
			}
			ticks.Next()
		}
	}
}

func (b *Broker) signInNeeded(now time.Time) bool {
	if loadErr := b.signInHolds.unreadBecause(); loadErr != nil {
		b.decideSignInHolds(loadErr, false)
	}
	here := ""
	if b.signInHolds.namesSignIns() {
		if _, thumbprint, err := b.SignIns.SignedIn(); err == nil {
			here = thumbprint
			if err := b.signInHolds.keepSignIn(thumbprint); err != nil {
				b.logger().Warn("the helper could not record that a sign-in its record named has left this box; a helper started again keeps it until it sees that again",
					"file", SignInBoxesNamed, "error", redact.File(err))
			}
		}
	}
	return b.signInHolds.needed(now, here)
}

func (b *Broker) loadSignInHolds() {
	if loadErr := b.signInHolds.load(b.SignInBoxesFile); loadErr != nil {
		b.decideSignInHolds(loadErr, true)
	}
}

func (b *Broker) decideSignInHolds(loadErr error, atStart bool) {
	missing := errors.Is(loadErr, fs.ErrNotExist)
	person, thumbprint := "", ""
	if !missing || !b.FirstOnMachine {
		var err error
		if person, thumbprint, err = b.SignIns.SignedIn(); err != nil {
			if atStart {
				b.logger().Warn("the helper has no record it can read of the boxes it enrolled under a person's sign-in, and cannot tell which sign-in is on this box; it saves no record and asks again at each tick",
					"file", SignInBoxesNamed, "error", loadErr, "sign_in_error", err)
			}
			return
		}
	}
	saveErr := b.signInHolds.decide(thumbprint)
	switch {
	case thumbprint != "":
		message := "the helper found no record of the boxes it enrolled under a person's sign-in, so a box a helper before it enrolled under the sign-in on this box may stand that no record names; it keeps that sign-in traded until it leaves this box, by a sign-out or a new agent-secrets login"
		attrs := []any{"person", person, "file", SignInBoxesNamed}
		if !missing {
			message = "the helper could not read the record of the boxes it enrolled under a person's sign-in, so a box enrolled under the sign-in on this box may stand that no record names; it keeps that sign-in traded until it leaves this box, by a sign-out or a new agent-secrets login"
			attrs = append(attrs, "error", loadErr)
		}
		b.logger().Warn(message, attrs...)
	case !missing:
		b.logger().Warn("the helper could not read the record of the boxes it enrolled under a person's sign-in, and nobody is signed in on this box, so no trade here keeps any of them; it starts the record again",
			"file", SignInBoxesNamed, "error", loadErr)
	}
	if saveErr != nil {
		b.logger().Warn("the helper could not save the record of the boxes it enrols under a person's sign-in; a helper started again decides again what it holds",
			"file", SignInBoxesNamed, "error", redact.File(saveErr))
	}
}

type signInHolds struct {
	mu         sync.Mutex
	file       string
	unread     error
	sessions   map[string]heldEnrollment
	boxes      map[string]string
	unrecorded map[string]bool
}

type heldEnrollment struct {
	until   time.Time
	machine bool
}

// signInHoldsFile is the content of SignInBoxesPath's file.
type signInHoldsFile struct {
	// Boxes is signInHolds.boxes: each enrollment id, with its sign-in's thumbprint.
	Boxes map[string]string `json:"boxes"`
	// SignInsWithUnrecordedBoxes is signInHolds.unrecorded, by thumbprint.
	SignInsWithUnrecordedBoxes []string `json:"sign_ins_with_unrecorded_boxes"`
}

func (h *signInHolds) needed(now time.Time, here string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if here != "" && h.unrecorded[here] {
		return true
	}
	for _, under := range h.boxes {
		if here != "" && under == here {
			return true
		}
	}
	for _, held := range h.sessions {
		if !held.machine && held.until.After(now) {
			return true
		}
	}
	return false
}

func (h *signInHolds) namesSignIns() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.boxes) > 0 || len(h.unrecorded) > 0
}

func (h *signInHolds) keepSignIn(here string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	dropped := false
	for thumbprint := range h.unrecorded {
		if thumbprint != here {
			delete(h.unrecorded, thumbprint)
			dropped = true
		}
	}
	for id, under := range h.boxes {
		if under != here {
			delete(h.boxes, id)
			dropped = true
		}
	}
	if !dropped {
		return nil
	}
	return h.saveLocked()
}

func (h *signInHolds) session(id string, until time.Time, signIn bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sessions == nil {
		h.sessions = map[string]heldEnrollment{}
	}
	h.sessions[id] = heldEnrollment{until: until, machine: !signIn}
}

func (h *signInHolds) box(id, under string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.boxes == nil {
		h.boxes = map[string]string{}
	}
	h.boxes[id] = under
	return h.saveLocked()
}

func (h *signInHolds) renewed(id string, until time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sessions == nil {
		h.sessions = map[string]heldEnrollment{}
	}
	held := h.sessions[id]
	held.until = until
	h.sessions[id] = held
}

func (h *signInHolds) ended(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.sessions, id)
	if _, held := h.boxes[id]; !held {
		return nil
	}
	delete(h.boxes, id)
	return h.saveLocked()
}

func (h *signInHolds) unreadBecause() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.unread
}

func (h *signInHolds) decide(thumbprint string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.unread = nil
	if thumbprint != "" {
		if h.unrecorded == nil {
			h.unrecorded = map[string]bool{}
		}
		h.unrecorded[thumbprint] = true
	}
	return h.saveLocked()
}

func (h *signInHolds) saveLocked() error {
	if h.file == "" || h.unread != nil {
		return nil
	}
	boxes := h.boxes
	if boxes == nil {
		boxes = map[string]string{}
	}
	data, err := json.Marshal(signInHoldsFile{Boxes: boxes, SignInsWithUnrecordedBoxes: sortedKeys(h.unrecorded)})
	if err != nil {
		return err
	}
	return writeFileOwnerOnly(h.file, data)
}

func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func (h *signInHolds) load(file string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.file = file
	data, err := os.ReadFile(file)
	if err != nil {
		h.unread = fmt.Errorf("read %s: %w", SignInBoxesNamed, redact.File(err))
		return h.unread
	}
	var kept signInHoldsFile
	if err := json.Unmarshal(data, &kept); err != nil {
		h.unread = fmt.Errorf("%s is no record of boxes and sign-ins", SignInBoxesNamed)
		return h.unread
	}
	if h.boxes == nil {
		h.boxes = map[string]string{}
	}
	for id, under := range kept.Boxes {
		if under != "" {
			h.boxes[id] = under
		}
	}
	if h.unrecorded == nil {
		h.unrecorded = map[string]bool{}
	}
	for _, thumbprint := range kept.SignInsWithUnrecordedBoxes {
		if thumbprint != "" {
			h.unrecorded[thumbprint] = true
		}
	}
	return nil
}
