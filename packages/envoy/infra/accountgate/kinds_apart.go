package accountgate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"k8s.io/client-go/util/retry"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natsproof"
)

// ClientBackup is the kind of the hub's backup.
const ClientBackup = "backup"

var staysGlobal = []string{ClientLoginService, ClientBackup, natsgrant.KindOperator}

func (g gate) closeGlobal(ctx context.Context) error {
	if len(g.request.LoginPrograms) == 0 {
		return nil
	}
	k := kindsGate{cluster: g.cluster, hub: g.request.Hub, job: g.request.Job, proofs: g.proofs, say: g.say, pace: g.pace}
	held, err := k.read(ctx)
	if err != nil || held.Data[natsproof.ApartKey] == g.request.Accounts {
		return err
	}
	missing, err := g.recorded(held.Data)
	if err == nil && len(missing) == 0 {
		missing, err = g.count(ctx, k)
	}
	if err == nil && len(missing) > 0 {
		g.say("The key " + natsproof.ApartKey + ", which says that " + globalAccount + " is closed, is not written in this update: " + strings.Join(missing, "; ") + ".")
	}
	return err
}

func (g gate) recorded(data map[string]string) ([]string, error) {
	held, err := recordsOf(data)
	return held.missing(g.request.LoginPrograms, g.clock.Now()), err
}

func (g gate) count(ctx context.Context, k kindsGate) (missing []string, err error) {
	hub, err := k.liveHub(ctx)
	if err != nil {
		return nil, err
	}
	var mark string
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() (err error) {
		mark, err = natsproof.BeginApart(ctx, g.proofs)
		return err
	}); err != nil {
		return nil, err
	}
	look, err := k.lookAt(ctx)
	if err != nil {
		return nil, err
	}
	if err := k.change(ctx, func(data map[string]string, held records) (map[string]string, error) {
		held = held.noting(look, k.pace, "")
		missing = look.missing(g.request.LoginPrograms, held.left, k.pace.logins)
		return held.into(data)
	}); err != nil {
		return nil, err
	}
	if users := len(hub.users) - hub.users.count(ClientLoginService); users > 0 {
		missing = append(missing, fmt.Sprintf("the hub's file holds %d users beside the login service's own", users))
	}
	if len(missing) > 0 {
		return missing, nil
	}
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		return natsproof.WriteApart(ctx, g.proofs, mark, g.request.Accounts, func(data map[string]string) error {
			if missing, err := g.recorded(data); err != nil || len(missing) > 0 {
				return errors.Join(err, errors.New(strings.Join(missing, "; ")))
			}
			return nil
		})
	}); err != nil {
		return []string{err.Error()}, nil
	}
	return nil, nil
}

func (r records) missing(programs []string, now time.Time) (missing []string) {
	for _, program := range programs {
		if _, known := r.logins[program]; !known {
			missing = append(missing, "no update of "+program+" has asked yet which kinds it lets into "+globalAccount)
		}
	}
	for _, program := range slices.Sorted(maps.Keys(r.logins)) {
		if !slices.Contains(programs, program) {
			missing = append(missing, program+" is a login program that loginPrograms does not name")
		}
		for _, entry := range r.logins[program].let {
			if why := entry.lets(now); why != "" {
				missing = append(missing, program+" was let go with a setting that lets "+why+" into "+globalAccount)
			}
		}
	}
	return slices.Compact(missing)
}

func (l ClientsLook) missing(programs []string, left map[string]time.Time, wait time.Duration) (missing []string) {
	for _, server := range l.silent() {
		missing = append(missing, server+" did not answer")
	}
	now := l.now()
	var last time.Time
	for _, c := range l.copies() {
		for _, kind := range natslayout.ChangingKinds() {
			if placed, ever := c.lastPlaced(kind, false); ever && placed.After(last) {
				last = placed
			}
		}
		switch {
		case !c.runs():
		case !slices.Contains(programs, c.Program):
			missing = append(missing, "a copy of "+c.Program+" runs, which loginPrograms does not name")
		case c.Unreadable:
			missing = append(missing, "a copy of "+c.Program+" shows a setting that this release cannot read")
		default:
			if why := c.setting.lets(now); why != "" {
				missing = append(missing, "a copy of "+c.Program+" lets "+why+" into "+globalAccount)
			}
		}
	}
	if passes := last.Add(wait); passes.After(now) {
		missing = append(missing, "a login into "+globalAccount+" from before can last until "+clockText(passes))
	}
	if short := l.shortLists(now.Add(-wait)); len(short) > 0 && slices.ContainsFunc(natslayout.ChangingKinds(), func(kind string) bool {
		since, noted := left[leftKey(kind, false)]
		return !noted || since.Add(wait).After(now)
	}) {
		missing = append(missing, fmt.Sprintf("%s cannot tell which connections ended in the last %s, and no look that long ago found %s closed", strings.Join(short, " and "), wait, globalAccount))
	}
	for _, server := range l.Servers {
		for _, clients := range server.Clients {
			if clients.Account == globalAccount && !slices.Contains(staysGlobal, clients.Kind) {
				missing = append(missing, fmt.Sprintf("%d of %s in %s on %s", clients.Count, clients.Kind, globalAccount, server.Name))
			}
		}
	}
	return missing
}

func (s setting) lets(now time.Time) string {
	var kinds []string
	for _, kind := range natslayout.ChangingKinds() {
		if !s.of(kind, now).settled(true) {
			kinds = append(kinds, kind)
		}
	}
	if s.shared {
		kinds = append(kinds, "a "+ClientShared)
	}
	return strings.Join(kinds, ", ")
}
