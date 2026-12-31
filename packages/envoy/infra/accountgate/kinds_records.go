package accountgate

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natsproof"
)

const (
	loginPrefix   = "login-"
	kindsLeftKey  = "kinds-left"
	timesAheadKey = "times-ahead"
)

type records struct {
	logins map[string]login
	left   map[string]time.Time
	ahead  []moment
}

type moment struct {
	Kind string    `json:"kind"`
	At   time.Time `json:"at"`
	Back bool      `json:"back,omitempty"`
}

type login struct {
	shown   *setting
	let     []setting
	since   time.Time
	rollout time.Duration
}

type loginText struct {
	Shown   *settingText  `json:"shown,omitempty"`
	Let     []settingText `json:"let,omitempty"`
	Since   time.Time     `json:"since,omitzero"`
	Rollout int           `json:"rolloutSeconds,omitempty"`
}

type settingText struct {
	Kinds  string `json:"kinds"`
	Native bool   `json:"native"`
	Shared bool   `json:"sharedLogins"`
}

func textOf(s setting) settingText {
	return settingText{Kinds: s.kinds.String(), Native: s.native, Shared: s.shared}
}

func (t settingText) setting() (setting, error) {
	kinds, err := natslayout.ParseKinds(t.Kinds)
	return setting{kinds: kinds, native: t.Native, shared: t.Shared}, err
}

func recordsOf(data map[string]string) (records, error) {
	held := records{logins: map[string]login{}, left: map[string]time.Time{}}
	for key, text := range data {
		program, isLogin := strings.CutPrefix(key, loginPrefix)
		var err error
		switch {
		case isLogin:
			held.logins[program], err = loginOf(text)
		case key == kindsLeftKey:
			err = json.Unmarshal([]byte(text), &held.left)
		case key == timesAheadKey:
			err = json.Unmarshal([]byte(text), &held.ahead)
		}
		if err != nil {
			return records{}, fmt.Errorf("the key %s of the ConfigMap %s has another form than this release writes: %w", key, natsproof.ProofsConfigMap, err)
		}
	}
	return held, nil
}

func loginOf(text string) (held login, err error) {
	var read loginText
	if err := json.Unmarshal([]byte(text), &read); err != nil {
		return login{}, err
	}
	if len(read.Let) == 0 {
		return login{}, errors.New("it names no setting that was let go")
	}
	held.since, held.rollout = read.Since, time.Duration(read.Rollout)*time.Second
	for _, entry := range read.Let {
		s, err := entry.setting()
		if err != nil {
			return login{}, err
		}
		held.let = append(held.let, s)
	}
	if read.Shown != nil {
		s, err := read.Shown.setting()
		if err != nil {
			return login{}, err
		}
		held.shown = &s
	}
	return held, nil
}

func (l login) last() setting { return l.let[len(l.let)-1] }

func (r records) into(data map[string]string) (map[string]string, error) {
	next := maps.Clone(data)
	if next == nil {
		next = map[string]string{}
	}
	maps.DeleteFunc(next, func(key, _ string) bool { return strings.HasPrefix(key, loginPrefix) })
	for program, held := range r.logins {
		next[loginPrefix+program] = held.text()
	}
	for key, value := range map[string]any{kindsLeftKey: r.left, timesAheadKey: r.ahead} {
		text, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		if next[key] = string(text); reflect.ValueOf(value).Len() == 0 {
			delete(next, key)
		}
	}
	return next, nil
}

func (r records) entries() (entries []setting) {
	for _, program := range slices.Sorted(maps.Keys(r.logins)) {
		entries = append(entries, r.logins[program].let...)
	}
	return entries
}

// noting is r with what look shows. updated is the program whose Deployment has just been updated to its end:
// no other look tells a copy that admits a shared login from one that does not.
func (r records) noting(look ClientsLook, p pace, updated string) records {
	next := records{logins: maps.Clone(r.logins), left: map[string]time.Time{}, ahead: r.ahead}
	if len(look.silent()) > 0 {
		next.left = r.left
		return next
	}
	now := look.now()
	for program, held := range next.logins {
		last := held.last()
		if !look.everShowed(program, last, held.since) {
			continue
		}
		held.shown = &last
		held.let = slices.DeleteFunc(slices.Clone(held.let), func(entry setting) bool {
			return !entry.shownAs(last) || program == updated && look.shows(program, last) && !entry.same(last)
		})
		next.logins[program] = held
	}
	if len(look.shortLists(now.Add(-p.logins))) == 0 {
		return next
	}
	for _, kind := range natslayout.ChangingKinds() {
		for _, own := range []bool{false, true} {
			if since, left := next.leftSince(look, kind, own, r.left[leftKey(kind, own)]); left {
				next.left[leftKey(kind, own)] = since
			}
		}
	}
	return next
}

func leftKey(kind string, own bool) string {
	if own {
		return kind + " own"
	}
	return kind + " global"
}

func (r records) leftSince(look ClientsLook, kind string, own bool, noted time.Time) (since time.Time, left bool) {
	now := look.now()
	since = cmp.Or(noted, now)
	if slices.ContainsFunc(r.entries(), func(entry setting) bool { return !entry.of(kind, now).settled(!own) }) {
		return time.Time{}, false
	}
	for _, c := range look.copies() {
		last, ever := c.lastPlaced(kind, own)
		if c.runs() && (c.Unreadable || !c.setting.of(kind, now).settled(!own)) {
			return time.Time{}, false
		}
		if ever && last.After(since) {
			since = last
		}
	}
	return since, true
}

func (l login) text() string {
	written := loginText{Since: l.since, Rollout: int(l.rollout / time.Second)}
	for _, entry := range l.let {
		written.Let = append(written.Let, textOf(entry))
	}
	if l.shown != nil {
		shown := textOf(*l.shown)
		written.Shown = &shown
	}
	text, err := json.Marshal(written)
	if err != nil {
		panic(err)
	}
	return string(text)
}
