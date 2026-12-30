package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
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

// groupsBody is PUT /v1/groups' body: when the sync read the set, and every group's members.
type groupsBody struct {
	AsOf   time.Time           `json:"as_of"`
	Groups map[string][]string `json:"groups"`
}

// groupsAnswer is PUT /v1/groups' answer: the revision the set the broker holds is at, and
// whether this write moved it.
type groupsAnswer struct {
	Revision int64 `json:"revision"`
	Changed  bool  `json:"changed"`
}

// replaceGroups makes the body the broker's whole set of group members (groups.Directory.Replace),
// as caller, the group-sync caller, told it.
func (s *server) replaceGroups(w http.ResponseWriter, r *http.Request, caller string) {
	if s.deps.Groups == nil {
		writeError(w, http.StatusServiceUnavailable, "GROUPS_OFF", "this broker keeps no group members")
		return
	}
	var body groupsBody
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxGroupsBodyBytes))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || decoder.More() || body.AsOf.IsZero() || body.Groups == nil {
		writeError(w, http.StatusBadRequest, "GROUPS_BODY", fmt.Sprintf(
			`the body is one JSON object of at most %d bytes: {"as_of": the RFC 3339 time the set was read, "groups": {"<group address>": ["<member address>", ...], ...}}`, maxGroupsBodyBytes))
		return
	}
	if ahead := body.AsOf.Sub(time.Now()); ahead > groupsAsOfAhead {
		writeError(w, http.StatusBadRequest, "GROUPS_AS_OF_AHEAD", fmt.Sprintf("as_of is %s past the broker's clock; a set is read before it is sent", ahead.Round(time.Second)))
		return
	}
	for group, members := range body.Groups {
		if !policy.ValidPersonOwner(record.CanonicalLogin(group)) {
			writeError(w, http.StatusBadRequest, "GROUP_ADDRESS_INVALID", fmt.Sprintf("%q is no group address", group))
			return
		}
		for _, member := range members {
			if !policy.ValidPersonOwner(record.CanonicalLogin(member)) {
				writeError(w, http.StatusBadRequest, "GROUP_ADDRESS_INVALID", fmt.Sprintf("%q, a member of %s, is no address", member, group))
				return
			}
		}
	}
	replaced, err := s.deps.Groups.Replace(r.Context(), body.AsOf, body.Groups, caller)
	if outdated := (groups.OutdatedError{}); errors.As(err, &outdated) {
		writeError(w, http.StatusConflict, "GROUPS_OUTDATED", fmt.Sprintf(
			"the broker holds a set read at %s, which this one, read at %s, is not newer than; nothing was written",
			outdated.Held.UTC().Format(time.RFC3339Nano), body.AsOf.UTC().Format(time.RFC3339Nano)))
		return
	}
	if err != nil {
		writeInternal(w, "set the group members", err)
		return
	}
	writeJSON(w, http.StatusOK, groupsAnswer{Revision: replaced.Revision, Changed: replaced.Changed})
}
