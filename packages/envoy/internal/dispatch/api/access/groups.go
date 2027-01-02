package access

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	maxGroupsBodyBytes = 8 << 20
	groupsAsOfAhead    = time.Minute
)

var (
	groupSetterRefusal      = apicode.Refusal{Condition: apicode.GroupSetterMissing, Code: apicode.GroupSetterRequired}
	groupsBodyRefusal       = apicode.Refusal{Condition: apicode.GroupsBodyMalformed, Code: apicode.GroupsBody}
	groupAddressRefusal     = apicode.Refusal{Condition: apicode.GroupAddressRefused, Code: apicode.GroupAddressInvalid}
	groupNamedTwiceRefusal  = apicode.Refusal{Condition: apicode.GroupRepeated, Code: apicode.GroupNamedTwice}
	groupMembersNullRefusal = apicode.Refusal{Condition: apicode.GroupMembersMissing, Code: apicode.GroupMembersNull}
	groupsAsOfAheadRefusal  = apicode.Refusal{Condition: apicode.GroupsReadAhead, Code: apicode.GroupsAsOfAhead}
	groupsOutdatedRefusal   = apicode.Refusal{Condition: apicode.GroupsNotNewer, Code: apicode.GroupsOutdated}
	groupSetStaleRefusal    = apicode.Refusal{Condition: apicode.GroupSetAged, Code: apicode.GroupSetStale}
)

type groupsInput struct {
	AsOf   time.Time           `json:"as_of" description:"When the role front's feed began to read the set from Google Workspace, in RFC 3339."`
	Groups map[string][]string `json:"groups" description:"Each group of DISPATCH_ROLE_GROUP's domain by its address, with the addresses of all its members; [] for a group with none."`
}

type groupsAnswer struct {
	AsOf    time.Time `json:"as_of" description:"When Google Workspace was read for the set that Dispatch holds after this write."`
	Changed []string  `json:"changed" nullable:"false" description:"The groups whose members this write changed, by the names Dispatch keeps them under (workspace.<local part>), in name order; empty when the set equals the one held."`
}

type groupsOutdated struct {
	Code     string    `json:"code" enum:"GROUPS_OUTDATED"`
	Error    string    `json:"error" description:"Why nothing was written, with both times."`
	HeldAsOf time.Time `json:"held_as_of" description:"When Google Workspace was read for the set that Dispatch holds. A feed whose own as_of equals it reads the refusal as its own earlier write, already held."`
}

type namedGroup struct {
	name    string
	members []string
}

func (s *Server) putGroups(w http.ResponseWriter, r *http.Request) {
	by, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxGroupsBodyBytes))
	asOf, raw, first := readGroupsBody(decoder)
	trailing := io.EOF
	if first == nil {
		trailing = decoder.Decode(&json.RawMessage{})
	}
	if tooLarge := (*http.MaxBytesError)(nil); errors.As(first, &tooLarge) || errors.As(trailing, &tooLarge) {
		core.WriteError(w, r, apicode.RequestTooLarge, fmt.Sprintf("request body exceeds %d bytes", maxGroupsBodyBytes))
		return
	}
	var named []namedGroup
	err := first
	if err == nil && !errors.Is(trailing, io.EOF) {
		err = errors.New("the body holds more than one JSON value")
	}
	if err == nil && (asOf.IsZero() || raw == nil) {
		err = errors.New("as_of or groups is missing")
	}
	if err == nil {
		named, err = namedGroups(raw)
	}
	if err != nil {
		core.WriteError(w, r, apicode.GroupsBody, fmt.Sprintf(
			`the body is one JSON object of at most %d bytes that gives each of its two keys once: {"as_of": the RFC 3339 time the set was read, "groups": {"<group address>": ["<member address>", ...], ...}}`, maxGroupsBodyBytes))
		return
	}
	now := s.Clock().Now()
	if ahead := asOf.Sub(now); ahead > groupsAsOfAhead {
		core.WriteError(w, r, apicode.GroupsAsOfAhead, fmt.Sprintf("as_of is %s past Dispatch's clock; a set is read before it is sent", ahead.Round(time.Second)))
		return
	}
	set, refusal, message := workspaceSet(asOf, named, access.RoleGroupDomain(s.Deps.RoleFront))
	if !refusal.IsZero() {
		core.WriteError(w, r, refusal, message)
		return
	}
	ctx := r.Context()
	var written access.WorkspaceGroupsWritten
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		written, err = access.PutWorkspaceGroups(ctx, tx, s.Deps.Events, set, now, by)
		return err
	})
	if outdated := (*access.GroupSetOutdatedError)(nil); errors.As(err, &outdated) {
		core.WriteBody(w, r, apicode.GroupsOutdated, 0, func(name string) any {
			return groupsOutdated{Code: name, Error: outdated.Error(), HeldAsOf: outdated.Held.UTC()}
		})
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, written.Events...)
	routing.WriteJSON(w, http.StatusOK, groupsAnswer{AsOf: written.AsOf.UTC(), Changed: append([]string{}, written.Changed...)})
}

func workspaceSet(asOf time.Time, named []namedGroup, domain string) (access.WorkspaceGroupSet, apicode.Code, string) {
	set := access.WorkspaceGroupSet{AsOf: asOf, Groups: make(map[string][]string, len(named))}
	seen := make(map[string]string, len(named))
	for _, group := range named {
		name, err := access.WorkspaceGroupName(group.name, domain)
		if err != nil {
			return access.WorkspaceGroupSet{}, apicode.GroupAddressInvalid, err.Error()
		}
		switch other, held := seen[name]; {
		case held && other == group.name:
			return access.WorkspaceGroupSet{}, apicode.GroupNamedTwice, fmt.Sprintf("%q is named twice; name each group once", group.name)
		case held:
			return access.WorkspaceGroupSet{}, apicode.GroupNamedTwice, fmt.Sprintf("%q and %q name one group, %s; name it once", other, group.name, name)
		}
		seen[name] = group.name
		if group.members == nil {
			return access.WorkspaceGroupSet{}, apicode.GroupMembersNull, fmt.Sprintf("the members of %q are null; a group with no member is []", group.name)
		}
		people := make([]string, 0, len(group.members))
		for _, member := range group.members {
			person, err := access.PersonPrincipal(member)
			if err != nil {
				return access.WorkspaceGroupSet{}, apicode.GroupAddressInvalid, fmt.Sprintf("%q, a member of %s, is no email", member, group.name)
			}
			people = append(people, person)
		}
		set.Groups[name] = people
	}
	return set, apicode.Code{}, ""
}

func readGroupsBody(decoder *json.Decoder) (asOf time.Time, groups json.RawMessage, err error) {
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return asOf, nil, cmp.Or(err, errors.New("the body is no JSON object"))
	}
	seen := make(map[string]bool, 2)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return asOf, nil, err
		}
		key, _ := token.(string)
		if seen[key] {
			return asOf, nil, fmt.Errorf("the body gives %q twice", key)
		}
		seen[key] = true
		switch key {
		case "as_of":
			err = decoder.Decode(&asOf)
		case "groups":
			err = decoder.Decode(&groups)
		default:
			err = fmt.Errorf("the body gives %q, which is neither as_of nor groups", key)
		}
		if err != nil {
			return asOf, nil, err
		}
	}
	_, err = decoder.Token()
	return asOf, groups, err
}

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
