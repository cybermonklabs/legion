// packages/envoy/cmd/cipher/gh_held.go
//
// The session's held grant of agent-secrets gh (gh.go): the release kept in the key dir, one file
// per session and set of profiles, and how a call reads it, checks it is still live, renews it and
// releases it anew.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// heldRelease is the session's held grant of its routed GitHub profiles, as the key dir holds it
// (mode 0600: the placeholder is the grant's proxy password while the grant lives): the grant and
// its request, the placeholder, the airlock's proxy and the CA certificate the proxy's
// certificates chain to, its end, nil for one that ends with the session, what it is held for
// (the enrollment, the broker and the targets), the hosts it binds, the last read that the broker
// holds it live, and when a call last asked for its successor and got none, nil where none has. It
// holds nothing of one call's own: each call writes the trust bundle gh reads under its own runtime
// or temporary directory (heldGhEnviron), which the sessions that share the key dir need not share,
// and which a restart can empty while the key dir keeps the release.
type heldRelease struct {
	GrantID           string     `json:"grant_id"`
	RequestID         string     `json:"request_id"`
	Placeholder       string     `json:"placeholder"`
	ProxyURL          string     `json:"proxy_url"`
	CACertificate     string     `json:"ca_certificate"`
	ExpiresAt         *time.Time `json:"expires_at"`
	Enrollment        string     `json:"enrollment"`
	Broker            string     `json:"broker"`
	Targets           []string   `json:"targets"`
	Hosts             []string   `json:"hosts"`
	CheckedAt         time.Time  `json:"checked_at"`
	SuccessorMissedAt *time.Time `json:"successor_missed_at,omitempty"`
}

// heldFor is what a held release is held for: the session's own enrollment, which in helper mode
// the helper's sign answer names (helperSessionID), the SHA-256 of the broker's
// address, never the address, and the grant's targets. A grant is one enrollment's, and the
// airlock refuses a grant whose enrollment has ended, so a release of one enrollment is never
// another's to run under.
type heldFor struct {
	enrollment, broker string
	targets            []string
}

// serves reports whether h is held for what f is.
func (h heldRelease) serves(f heldFor) bool {
	return h.Enrollment == f.enrollment && h.Broker == f.broker && slices.Equal(h.Targets, f.targets)
}

// ended reports whether h's grant has ended at now.
func (h heldRelease) ended(now time.Time) bool {
	return h.ExpiresAt != nil && !now.Before(*h.ExpiresAt)
}

// complete reports whether h holds all that a call runs gh under: the grant and its request, the
// placeholder, the proxy, and the hosts the grant binds, without which NO_PROXY could keep a
// caller's entry that sends a GitHub host past the airlock. take writes no other release, and
// readHeld reads no other.
func (h heldRelease) complete() bool {
	return h.GrantID != "" && h.RequestID != "" && h.Placeholder != "" && h.ProxyURL != "" && len(h.Hosts) > 0
}

// until is when h's grant ends, as a line names it: its end in RFC 3339, or the end of the session
// for a grant that lasts as long.
func (h heldRelease) until() string {
	if h.ExpiresAt == nil {
		return "this session ends"
	}
	return h.ExpiresAt.UTC().Format(time.RFC3339)
}

// renewDue reports whether a call at now asks for a successor of h's grant: less than
// ghRenewWithin is left of it, and no call asked for one and got none in the last
// ghSuccessorAskEvery. Without that wait a broker that gives none (a policy capping the grant's
// lifetime, an outage, a successor waiting for a person) would be asked at every call.
func (h heldRelease) renewDue(now time.Time) bool {
	if h.ExpiresAt == nil || h.ExpiresAt.Sub(now) >= ghRenewWithin {
		return false
	}
	return h.SuccessorMissedAt == nil || now.Before(*h.SuccessorMissedAt) || now.Sub(*h.SuccessorMissedAt) >= ghSuccessorAskEvery
}

// fresh reports whether a call at now may run under h with no question to the broker: h serves f,
// its grant has not ended, a call does not ask for its successor, and the broker held it live less
// than ghLiveReadEvery ago.
func (h heldRelease) fresh(f heldFor, now time.Time) bool {
	return h.serves(f) && !h.ended(now) && !h.renewDue(now) && h.checked(now)
}

// checked reports whether the broker held h's grant live less than ghLiveReadEvery before now.
func (h heldRelease) checked(now time.Time) bool {
	return !now.Before(h.CheckedAt) && now.Sub(h.CheckedAt) < ghLiveReadEvery
}

// readHeld is the held release at path, false where there is none, or one that cannot be read or
// is not complete.
func readHeld(path string) (heldRelease, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return heldRelease{}, false
	}
	var held heldRelease
	if json.Unmarshal(data, &held) != nil || !held.complete() {
		return heldRelease{}, false
	}
	return held, true
}

// writeHeld writes held at path, renamed into place whole, mode 0600.
func writeHeld(path string, held heldRelease) error {
	data, err := json.Marshal(held)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(path, data); err != nil {
		return fmt.Errorf("write the held release in %s: %w", ghDirName(ghHeldDir), err)
	}
	return nil
}

// ghDir is the directory leaf under the key dir (keyDir), made where it is not there, the key dir
// too, mode 0700, and refused unless this user alone holds it: it holds a grant's placeholder and
// the git gh runs.
func ghDir(leaf string) (string, error) {
	keys := keyDir()
	if err := os.Mkdir(keys, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("make %s: %w", keyDirName(), err)
	}
	dir := filepath.Join(keys, leaf)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("make %s: %w", ghDirName(leaf), err)
	}
	info, err := os.Lstat(dir)
	switch {
	case err != nil:
		return "", fmt.Errorf("read %s: %w", ghDirName(leaf), err)
	case !info.IsDir():
		return "", fmt.Errorf("%s is not a directory (a symbolic link is not one); remove it", ghDirName(leaf))
	case info.Mode().Perm()&0o077 != 0:
		return "", fmt.Errorf("%s is mode %04o, which lets other users read or replace what this session's gh runs with; run chmod 700 on it", ghDirName(leaf), info.Mode().Perm())
	}
	if uid, ok := fileOwner(info); ok && uid != os.Getuid() {
		return "", fmt.Errorf("%s is owned by uid %d, not this user (uid %d); remove it", ghDirName(leaf), uid, os.Getuid())
	}
	return dir, nil
}

// ghDirName is how a message names the directory leaf under the key dir: by the key dir's name
// (keyDirName), never its path.
func ghDirName(leaf string) string { return leaf + " in " + keyDirName() }

// ghHolder holds one session's grant of its routed GitHub profiles: the broker, the session's
// signer, the profiles and targets, what the release is held for and where, and where its lines
// go.
type ghHolder struct {
	ctx       context.Context
	c         *client
	signer    Signer
	names     []string
	locations []string
	serving   heldFor
	path      string
	src       func() source
	stderr    io.Writer
}

// ghEnd is how holding the session's grant ended: held, so gh runs, or refused for a reason
// cmdGh answers with its exit code. Its zero value is ghFailed, so an end no return set runs no
// gh.
type ghEnd int

const (
	ghFailed  ghEnd = iota // anything else stopped it: exit 1
	ghHeld                 // a grant is held: gh runs under it
	ghUsage                // the call or the release cannot be carried out as asked: exitUsageError
	ghPending              // a person has not decided within the wait: exitPending
	ghDenied               // the request was denied: exitDenied
)

// holdGhGrant is the held release a call of profiles and targets runs under. A call reads it from
// the key dir and asks the broker nothing while it is fresh. Otherwise it takes the release's
// flock, reads it again, which a call that held the flock before it may have just written, and,
// where it is this session's own, of this broker and these targets, and has not ended, reads at
// most once a ghLiveReadEvery that the grant is still among the caller's own live grants, and
// asks for a successor (--replaces) once less than ghRenewWithin is left; where there is none, it
// is another session's, another broker's or other targets', it has ended, or the caller no longer
// holds its grant, it releases a new grant. Any end but ghHeld means gh does not run: there is no
// direct path to GitHub.
func holdGhGrant(profiles, targets []string, stderr io.Writer) (heldRelease, ghEnd) {
	names := slices.Compact(slices.Sorted(slices.Values(profiles)))
	if len(names) == 0 {
		fmt.Fprintf(stderr, "agent-secrets gh: no GitHub profile to hold: give --profiles or set %s; nothing ran\n", ghProfilesVar)
		return heldRelease{}, ghUsage
	}
	for _, name := range names {
		if !ghProfileName.MatchString(name) {
			fmt.Fprintln(stderr, "agent-secrets gh: a profile name holds a character a profile's name does not (not printed); nothing ran")
			return heldRelease{}, ghUsage
		}
	}
	locations, err := record.TargetLocations(names, targets)
	if err != nil {
		ghNothingRan(stderr, err)
		return heldRelease{}, ghUsage
	}
	base, enrollment, signer, err := sessionContext(stderr)
	if err != nil {
		if sessionFailed(stderr, "agent-secrets gh", err) == exitUsageError {
			return heldRelease{}, ghUsage
		}
		return heldRelease{}, ghFailed
	}
	if enrollment == "" {
		// Helper mode: sessionContext names no enrollment (renew reads "" as that mode), and the
		// helper, which holds each session's key, names the session this process is in.
		if enrollment, err = helperSessionID(); err != nil {
			ghNothingRan(stderr, err)
			return heldRelease{}, ghFailed
		}
	}
	dir, err := ghDir(ghHeldDir)
	if err != nil {
		ghNothingRan(stderr, err)
		return heldRelease{}, ghFailed
	}
	c := newClient(base)
	ctx := context.Background()
	broker := sha256.Sum256([]byte(c.baseURL.Raw()))
	// One file per session and set of profiles: a machine's helper sessions share the key dir and
	// each holds a grant of its own enrollment, so one name for all of them would have each call
	// release again over the last one's file. The session is named by a hash of its enrollment,
	// which is no secret but is no part of a file name either.
	session := sha256.Sum256([]byte(enrollment))
	file := filepath.Join(dir, strings.Join(names, "+")+"."+hex.EncodeToString(session[:6]))
	h := &ghHolder{
		ctx: ctx, c: c, signer: signer, names: names, locations: locations, stderr: stderr,
		serving: heldFor{enrollment: enrollment, broker: hex.EncodeToString(broker[:]), targets: locations},
		path:    file + ".json",
		src:     sync.OnceValue(func() source { return c.source(ctx) }),
	}
	if held, found := readHeld(h.path); found && held.fresh(h.serving, time.Now()) {
		return held, ghHeld
	}
	unlock, err := lockGhHeld(file + ".lock")
	if err != nil {
		ghNothingRan(stderr, err)
		return heldRelease{}, ghFailed
	}
	defer unlock()
	return h.hold()
}

// hold is holdGhGrant's work under the flock.
func (h *ghHolder) hold() (heldRelease, ghEnd) {
	now := time.Now()
	held, found := readHeld(h.path)
	if !found || !held.serves(h.serving) || held.ended(now) {
		return h.release()
	}
	if !held.checked(now) {
		live, err := h.live(held)
		if err != nil {
			refuse(h.stderr, "agent-secrets gh", h.src(), err)
			return heldRelease{}, ghFailed
		}
		if !live {
			return h.release()
		}
		held.CheckedAt = now
		if err := writeHeld(h.path, held); err != nil {
			ghNothingRan(h.stderr, err)
			return heldRelease{}, ghFailed
		}
	}
	if held.renewDue(now) {
		return h.renew(held)
	}
	return held, ghHeld
}

// live reports whether the grant held is this session's own and still live: the broker lists it
// among the caller's own grants (GET /v1/enrollments/self). The request's own state is not the
// answer: a request reads granted while its grant's enrollment is dormant, and the airlock
// refuses every call under such a grant. An enrollment the broker no longer holds (403, 404,
// ENROLLMENT_NOT_LIVE) holds no grant.
func (h *ghHolder) live(held heldRelease) (bool, error) {
	self, _, err := h.c.Self(h.ctx, h.signer)
	var refused *apiError
	switch {
	case enrollmentNotLive(err):
		return false, nil
	case errors.As(err, &refused) && (refused.Status == http.StatusNotFound || refused.Status == http.StatusForbidden):
		return false, nil
	case err != nil:
		return false, err
	}
	return slices.ContainsFunc(self.Grants, func(g Grant) bool { return g.GrantID == held.GrantID }), nil
}

// renew asks for a successor of held's grant, of the same names, targets and lifetime, and holds
// it. A held grant the broker no longer holds (NOT_FOUND) is released anew. Where the broker gives
// no successor, held stays the call's, and the held release records when (successorMissed), so no
// call asks again for ghSuccessorAskEvery: the grant lasts until its session ends
// (GRANT_NEVER_ENDS) or ends after any successor would (SUCCESSOR_NOT_LATER), quietly; the ask
// failed, or its successor is not granted (one waiting for a person), with a line that says so.
func (h *ghHolder) renew(held heldRelease) (heldRelease, ghEnd) {
	lifetime := int(ghGrantLifetime / time.Second)
	result, _, err := h.c.CreateRequest(h.ctx, h.signer, h.names, ghReleaseReason, &lifetime, requestSessionID(), h.locations, &held.GrantID)
	var refused *apiError
	switch {
	case errors.As(err, &refused) && refused.Code == "NOT_FOUND":
		return h.release()
	case errors.As(err, &refused) && (refused.Code == "GRANT_NEVER_ENDS" || refused.Code == "SUCCESSOR_NOT_LATER"):
		return h.successorMissed(held)
	case err != nil:
		fmt.Fprintf(h.stderr, "agent-secrets gh: no successor of grant %s: %s; gh runs under it until %s\n",
			idWords(h.c.baseURL, held.GrantID), refusalText(h.src(), err), held.until())
		return h.successorMissed(held)
	}
	if err := grantedLifetime(h.ctx, h.c, h.signer, result, &lifetime); err != nil {
		fmt.Fprintf(h.stderr, "agent-secrets gh: no successor of grant %s: %s; gh runs under it until %s\n",
			idWords(h.c.baseURL, held.GrantID), refusalText(h.src(), err), held.until())
		return h.successorMissed(held)
	}
	if result.State != "granted" || result.GrantID == nil {
		fmt.Fprintf(h.stderr, "agent-secrets gh: the successor of grant %s is %s, not granted; gh runs under grant %s until %s\n",
			idWords(h.c.baseURL, held.GrantID), h.c.baseURL.Words(strconv.Quote(result.State)), idWords(h.c.baseURL, held.GrantID), held.until())
		return h.successorMissed(held)
	}
	return h.take(*result.GrantID, result.RequestID)
}

// successorMissed records in the held release that a call asked for held's successor now and got
// none, and runs gh under held.
func (h *ghHolder) successorMissed(held heldRelease) (heldRelease, ghEnd) {
	now := time.Now()
	held.SuccessorMissedAt = &now
	if err := writeHeld(h.path, held); err != nil {
		ghNothingRan(h.stderr, err)
		return heldRelease{}, ghFailed
	}
	return held, ghHeld
}

// release asks for a new grant of the profiles, or joins one pending for them, waits for its
// decision as the exec form does (askAndWait), and holds it.
func (h *ghHolder) release() (heldRelease, ghEnd) {
	lifetime := int(ghGrantLifetime / time.Second)
	got, end := askAndWait(h.ctx, h.c, h.signer, h.names, h.locations, ghReleaseReason, &lifetime, nil, ghApprovalWait, h.src, h.stderr)
	switch end {
	case askRefused:
		return heldRelease{}, ghFailed
	case askStillWaiting:
		return heldRelease{}, ghPending
	}
	switch got.state {
	case "granted":
	case "pending":
		fmt.Fprintf(h.stderr, "agent-secrets gh: request %s to %s is still waiting for approval; nothing ran. %s\n", got.shownID, h.src(), statusHint(h.c.baseURL, got.requestID))
		return heldRelease{}, ghPending
	case "denied":
		fmt.Fprintf(h.stderr, "agent-secrets gh: request %s to %s was denied%s\n", got.shownID, h.src(), deniedBecause(h.c.baseURL, got.detail))
		projectHint(h.stderr, got.detail)
		return heldRelease{}, ghDenied
	default:
		fmt.Fprintf(h.stderr, "agent-secrets gh: request %s to %s was %s; nothing ran\n", got.shownID, h.src(), h.c.baseURL.Words(strconv.Quote(got.state)))
		return heldRelease{}, ghFailed
	}
	if got.grantID == nil {
		fmt.Fprintf(h.stderr, "agent-secrets gh: request %s was granted but its grant from %s is no longer live; nothing ran\n", got.shownID, h.src())
		return heldRelease{}, ghFailed
	}
	return h.take(*got.grantID, got.requestID)
}

// take releases grantID's values and holds them: every profile must come behind the airlock, since
// gh is handed a placeholder and never a token, and the release must be complete, or no later call
// could read it and each would release the grant again.
func (h *ghHolder) take(grantID, requestID string) (heldRelease, ghEnd) {
	values, err := h.c.GrantValues(h.ctx, h.signer, grantID, releaseCall{Command: []string{"agent-secrets", "gh"}, Reason: ghReleaseReason})
	if err != nil {
		refuse(h.stderr, "agent-secrets gh", h.src(), err)
		return heldRelease{}, ghFailed
	}
	if len(h.locations) > 0 && !slices.Equal(values.Locations, h.locations) {
		fmt.Fprintf(h.stderr, "agent-secrets gh: %s released %s without its targets, as a broker from before --target does; nothing ran\n", h.src(), strings.Join(h.names, ", "))
		return heldRelease{}, ghUsage
	}
	var hosts []string
	for _, name := range h.names {
		held, behind := AirlockName{}, false
		if values.Airlock != nil {
			held, behind = values.Airlock.Names[name]
		}
		if !behind {
			fmt.Fprintf(h.stderr, "agent-secrets gh: the grant from %s released %s outside cipher's airlock, and gh is handed a placeholder, never a token; nothing ran\n", h.src(), name)
			return heldRelease{}, ghFailed
		}
		hosts = append(hosts, held.Hosts...)
	}
	if _, err := airlockProxyURL(values.Airlock); err != nil {
		ghNothingRan(h.stderr, err)
		return heldRelease{}, ghFailed
	}
	held := heldRelease{
		GrantID: grantID, RequestID: requestID, Placeholder: values.Airlock.ProxyPassword, ProxyURL: values.Airlock.ProxyURL,
		CACertificate: values.Airlock.CACertificate, ExpiresAt: values.ExpiresAt, Enrollment: h.serving.enrollment,
		Broker: h.serving.broker, Targets: h.serving.targets, Hosts: foldedHosts(hosts), CheckedAt: time.Now(),
	}
	if !held.complete() {
		fmt.Fprintf(h.stderr, "agent-secrets gh: the release of %s from %s names no grant, request, proxy password or bound host, which gh runs under; nothing ran\n", strings.Join(h.names, ", "), h.src())
		return heldRelease{}, ghFailed
	}
	if err := writeHeld(h.path, held); err != nil {
		ghNothingRan(h.stderr, err)
		return heldRelease{}, ghFailed
	}
	fmt.Fprintf(h.stderr, "agent-secrets gh: %s from %s held for this session's gh until %s\n", strings.Join(h.names, ", "), h.src(), held.until())
	return held, ghHeld
}
