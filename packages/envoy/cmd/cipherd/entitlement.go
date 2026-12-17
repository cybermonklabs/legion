package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/entitlement"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// entitlementFirstReadWait bounds how long the boot waits for the entitlement view's first full
// read before it serves: until that read ends every person of the Workspace's domains is refused,
// so a moment's wait spares the first callers a refusal, and a Workspace that does not answer holds
// the boot no longer than this.
const entitlementFirstReadWait = 15 * time.Second

// membershipReadEvery and membershipStaleAfter are the membership reader's schedule: it reads each
// group a caller may ask about every five minutes and answers nothing from a read older than ten,
// so a membership answer is at most ten minutes old and one failed read leaves the answer standing.
const (
	membershipReadEvery  = 5 * time.Minute
	membershipStaleAfter = 10 * time.Minute
)

// entitlementEndedActor is the actor every row EndPerson writes for an entitlement that ended
// records: the broker, on its view's word.
const entitlementEndedActor = "broker:entitlement-ended"

// channelToken is the form Google takes a channel's token in: at most 256 characters, and here at
// least 32 of the URL-safe ones, so a token is no guess.
var channelToken = regexp.MustCompile(`^[A-Za-z0-9_-]{32,256}$`)

// entitlementParts is what newEntitlement builds: the view, nil where BROKER_ENTITLEMENT_GROUPS
// names no group, and the membership reader, nil where no BROKER_ENTITLEMENT_CALLERS entry lists a
// group.
type entitlementParts struct {
	view       *entitlement.View
	membership *groups.Reader
}

// newEntitlement builds the entitlement view where the deployment names roster groups, starts it
// on serving with the peer fan-out that carries a pushed change to every broker process, and waits
// for its first full read, at most entitlementFirstReadWait; and builds the membership reader
// where a caller may ask about a group, started on serving with every such group wanted. Both read
// with the group reader's token (BROKER_DIRECTORY_ACCOUNT). When a person stops being entitled the
// view ends what they hold through enr (enroll.Service.EndPerson), the revocation path a person's
// own revoke takes, and at its first good full read it does so for every person who holds something
// (enroll.Service.PeopleHolding) and is not entitled.
func newEntitlement(serving context.Context, cfg config.Config, st *store.Store, enr *enroll.Service, groupReader *groups.Reader, sender string) (entitlementParts, error) {
	var parts entitlementParts
	if len(cfg.EntitlementGroups) > 0 {
		token, err := readChannelToken(cfg.EntitlementChannelTokenFile)
		if err != nil {
			return entitlementParts{}, err
		}
		specs := make([]entitlement.GroupSpec, 0, len(cfg.EntitlementGroups))
		for _, group := range cfg.EntitlementGroups {
			specs = append(specs, entitlement.GroupSpec{Address: group.Address, EndAttribute: group.EndAttribute})
		}
		parts.view, err = entitlement.New(entitlement.Config{
			Groups: specs, Holders: enr.PeopleHolding, Source: groupReader.Source,
			CloudIdentityURL: cfg.CloudIdentityURL, DirectoryURL: cfg.DirectoryURL,
			ReceiverURL: cfg.EntitlementReceiverURL, ChannelToken: token, Log: slog.Default(),
			OnEnded: func(ctx context.Context, person string) { endEntitlement(ctx, enr, person) },
			Notify:  entitlement.Notifier(st.Pool, sender),
		})
		if err != nil {
			return entitlementParts{}, err
		}
		go (&entitlement.Listener{Sender: sender, Dial: st.Listener, Reread: parts.view.Reread}).Run(serving)
		parts.view.Start(serving)
		first, cancel := context.WithTimeout(serving, entitlementFirstReadWait)
		parts.view.WaitFirstRead(first)
		cancel()
		slog.Info("entitlement view", "state", "on", "groups", len(specs), "receiver", cfg.EntitlementReceiverURL)
	} else {
		slog.Info("entitlement view", "state", "off", "reason", "BROKER_ENTITLEMENT_GROUPS is not set")
	}
	if asked := entitlementGroupsAsked(cfg.EntitlementCallers); len(asked) > 0 {
		parts.membership = &groups.Reader{BaseURL: cfg.DirectoryURL, Source: groupReader.Source, Log: slog.Default(),
			Every: membershipReadEvery, StaleAfter: membershipStaleAfter}
		parts.membership.Start(serving)
		parts.membership.Want(asked)
	}
	return parts, nil
}

// endEntitlement ends what person holds once their entitlement has ended, and logs what it ended.
func endEntitlement(ctx context.Context, enr *enroll.Service, person string) {
	ended, err := enr.EndPerson(ctx, person, entitlementEndedActor, "their roster membership ended")
	if err != nil {
		slog.Error("broker: entitlement: ending what a person held failed", "person", person, "error", err)
		return
	}
	slog.Info("broker: entitlement ended", "person", person, "sign_ins", ended.SignIns, "credentials", ended.Credentials, "enrollments", ended.Enrollments)
}

// entitlementGroupsAsked is every group a BROKER_ENTITLEMENT_CALLERS entry lets its caller ask
// about, sorted, once each.
func entitlementGroupsAsked(callers map[identity.Account]api.EntitlementCaller) []string {
	var asked []string
	for _, caller := range callers {
		asked = append(asked, caller.Groups...)
	}
	slices.Sort(asked)
	return slices.Compact(asked)
}

// readChannelToken reads the channel token from path, trimmed, and refuses one of another form.
// The refusal never quotes the file's contents.
func readChannelToken(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("BROKER_ENTITLEMENT_CHANNEL_TOKEN_FILE: %w", errors.Unwrap(err))
	}
	token := strings.TrimSpace(string(raw))
	if !channelToken.MatchString(token) {
		return "", errors.New("BROKER_ENTITLEMENT_CHANNEL_TOKEN_FILE must hold one token of 32 to 256 characters of A-Z, a-z, 0-9, _ and -")
	}
	return token, nil
}

// newHoldGate is the hold gate (internal/cipher/hold) where the broker has Dispatch to ask or an
// entitlement view to read, nil where it has neither. The view is asked first, with no I/O.
func newHoldGate(cfg hold.Config, view *entitlement.View) *hold.Gate {
	if view != nil {
		cfg.Entitlement = view
	}
	if cfg.Access == nil && cfg.Entitlement == nil {
		return nil
	}
	return hold.New(cfg)
}
