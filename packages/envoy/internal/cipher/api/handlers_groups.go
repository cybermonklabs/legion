package api

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/groups"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
)

const (
	// maxGroupsBodyBytes bounds PUT /v1/groups' body, every group's members in one write: some
	// hundred thousand memberships of 80-byte addresses, far past any one directory a sync reads.
	maxGroupsBodyBytes = 8 << 20
	// groupsAsOfAhead is how far past the broker's clock a set's as_of may be: a set read in the
	// future would refuse every later write until then (groups.ErrOutdated) and hold as fresh past
	// its own age, so one further ahead than the two clocks can differ is refused.
	groupsAsOfAhead = time.Minute
)

// groupsBody is PUT /v1/groups' body: when the sync read the set, and every group's members. It is
// read in body order (readGroupsBody), and the groups object is kept raw and read in body order
// too (namedGroups), so a key or a group the body gives twice is refused rather than dropped, as a
// decode into a struct or a map would drop all but the last.
type groupsBody struct {
	AsOf   time.Time
	Groups json.RawMessage
}

// readGroupsBody reads one JSON object from decoder in body order: as_of and groups, each at most
// once and spelt exactly so. An error is a value that is no such object, a key other than those
// two, or one of them given twice.
func readGroupsBody(decoder *json.Decoder) (groupsBody, error) {
	var body groupsBody
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return body, cmp.Or(err, errors.New("the body is no JSON object"))
	}
	seen := make(map[string]bool, 2)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return body, err
		}
		key, _ := token.(string)
		if seen[key] {
			return body, fmt.Errorf("the body gives %q twice", key)
		}
		seen[key] = true
		switch key {
		case "as_of":
			err = decoder.Decode(&body.AsOf)
		case "groups":
			err = decoder.Decode(&body.Groups)
		default:
			err = fmt.Errorf("the body gives %q, which is neither as_of nor groups", key)
		}
		if err != nil {
			return body, err
		}
	}
	_, err := decoder.Token()
	return body, err
}

// namedGroup is one group a body names, spelt as the body spells it.
type namedGroup struct {
	name    string
	members []string
}

// namedGroups reads a body's groups object in body order. Each name is kept as the body gives it,
// a repeated name included, and members are nil where the body gives null. An error is a value
// that is no object of string arrays.
func namedGroups(raw json.RawMessage) ([]namedGroup, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return nil, errors.New("groups is no JSON object")
	}
	var named []namedGroup
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		name, _ := key.(string)
		var members []string
		if err := decoder.Decode(&members); err != nil {
			return nil, err
		}
		named = append(named, namedGroup{name: name, members: members})
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	return named, nil
}

// groupsAnswer is PUT /v1/groups' answer.
type groupsAnswer struct {
	// Revision is the revision the set the broker holds is at after this write.
	Revision int64 `json:"revision"`
	// Changed is whether this write moved the revision: false where the set equals the held one.
	Changed bool `json:"changed"`
}

// outdatedRefusal is the 409 GROUPS_OUTDATED body.
type outdatedRefusal struct {
	// The refusal's code, GROUPS_OUTDATED.
	Code string `json:"code"`
	// Why nothing was written, with both times.
	Error string `json:"error"`
	// When the sync read the set the broker holds, to the microsecond the store keeps. A sync
	// whose own as_of equals it reads the refusal as its own earlier write, already held.
	HeldAsOf time.Time `json:"held_as_of"`
}

// writeOutdatedRefusal is writeError for a set that is not newer than the held one, whose body
// carries held, the held set's as_of, as held_as_of (outdatedRefusal).
func writeOutdatedRefusal(w http.ResponseWriter, status int, code, msg string, held time.Time) {
	writeJSON(w, status, outdatedRefusal{Code: code, Error: msg, HeldAsOf: held})
}

// replaceGroups makes the body the broker's whole set of group members (groups.Directory.Replace),
// as caller, the group-sync caller, told it.
func (s *server) replaceGroups(w http.ResponseWriter, r *http.Request, caller string) {
	if s.deps.Groups == nil {
		writeError(w, http.StatusServiceUnavailable, "GROUPS_OFF", "this broker keeps no group members")
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxGroupsBodyBytes))
	body, first := readGroupsBody(decoder)
	trailing := io.EOF
	if first == nil {
		trailing = decoder.Decode(&json.RawMessage{})
	}
	if tooLarge := (*http.MaxBytesError)(nil); errors.As(first, &tooLarge) || errors.As(trailing, &tooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", fmt.Sprintf("request body exceeds %d bytes", maxGroupsBodyBytes))
		return
	}
	var named []namedGroup
	err := first
	if err == nil && !errors.Is(trailing, io.EOF) {
		err = errors.New("the body holds more than one JSON value")
	}
	if err == nil && (body.AsOf.IsZero() || body.Groups == nil) {
		err = errors.New("as_of or groups is missing")
	}
	if err == nil {
		named, err = namedGroups(body.Groups)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "GROUPS_BODY", fmt.Sprintf(
			`the body is one JSON object of at most %d bytes that gives each of its two keys once: {"as_of": the RFC 3339 time the set was read, "groups": {"<group address>": ["<member address>", ...], ...}}`, maxGroupsBodyBytes))
		return
	}
	if ahead := body.AsOf.Sub(time.Now()); ahead > groupsAsOfAhead {
		writeError(w, http.StatusBadRequest, "GROUPS_AS_OF_AHEAD", fmt.Sprintf("as_of is %s past the broker's clock; a set is read before it is sent", ahead.Round(time.Second)))
		return
	}
	set := make(map[string][]string, len(named))
	seen := make(map[string]string, len(named))
	for _, g := range named {
		canonical := record.CanonicalLogin(g.name)
		if !policy.ValidPersonOwner(canonical) {
			writeError(w, http.StatusBadRequest, "GROUP_ADDRESS_INVALID", fmt.Sprintf("%q is no group address", g.name))
			return
		}
		switch other, ok := seen[canonical]; {
		case ok && other == g.name:
			writeError(w, http.StatusBadRequest, "GROUP_NAMED_TWICE", fmt.Sprintf("%q is named twice; name each group once", g.name))
			return
		case ok:
			writeError(w, http.StatusBadRequest, "GROUP_NAMED_TWICE", fmt.Sprintf("%q and %q name one group, %s; name it once", other, g.name, canonical))
			return
		}
		seen[canonical] = g.name
		if g.members == nil {
			writeError(w, http.StatusBadRequest, "GROUP_MEMBERS_NULL", fmt.Sprintf("the members of %q are null; a group with no member is []", g.name))
			return
		}
		for _, member := range g.members {
			if !policy.ValidPersonOwner(record.CanonicalLogin(member)) {
				writeError(w, http.StatusBadRequest, "GROUP_ADDRESS_INVALID", fmt.Sprintf("%q, a member of %s, is no address", member, g.name))
				return
			}
		}
		set[g.name] = g.members
	}
	replaced, err := s.deps.Groups.Replace(r.Context(), body.AsOf, set, caller)
	if outdated := (groups.OutdatedError{}); errors.As(err, &outdated) {
		writeOutdatedRefusal(w, http.StatusConflict, "GROUPS_OUTDATED", fmt.Sprintf(
			"the broker holds a set read at %s, which this one, read at %s, is not newer than; nothing was written",
			outdated.Held.UTC().Format(time.RFC3339Nano), body.AsOf.UTC().Format(time.RFC3339Nano)), outdated.Held.UTC())
		return
	}
	if err != nil {
		writeInternal(w, "set the group members", err)
		return
	}
	writeJSON(w, http.StatusOK, groupsAnswer{Revision: replaced.Revision, Changed: replaced.Changed})
}
