package core

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

func HostedSession(session envoy.Session) envoy.Session {
	session.Host = cmp.Or(session.Host, session.MachineID)
	return session
}

func projectsNamedByRole(claim string) []string {
	project, role := contracts.ParseRoleClaimKey(claim)
	named := []string{project, contracts.RoleProject(role)}
	if _, issue, _, ok := legionclaim.CutClaimToken(role); ok {
		if project, ok := contracts.IssueProject(issue); ok {
			named = append(named, project)
		}
	}
	return slices.DeleteFunc(named, func(project string) bool { return project == contracts.NoProject })
}

func RoleNamesOneOf(role string, projects []string) bool {
	return slices.ContainsFunc(projectsNamedByRole(role), func(project string) bool { return slices.Contains(projects, project) })
}

func RolesNamingNoneOf(roles, projects []string) []string {
	if len(projects) == 0 {
		return roles
	}
	return slices.DeleteFunc(slices.Clone(roles), func(role string) bool { return RoleNamesOneOf(role, projects) })
}

func SessionsByRoleProject(sessions []envoy.Session) map[string][]int {
	named := map[string][]int{}
	for index, session := range sessions {
		for _, role := range session.Roles {
			for _, project := range projectsNamedByRole(role) {
				if held := named[project]; len(held) == 0 || held[len(held)-1] != index {
					named[project] = append(held, index)
				}
			}
		}
	}
	return named
}

type AgentsListing struct {
	once    sync.Once
	err     error
	IDs     []string       `json:"-" dispatch:"private"`
	Slots   map[string]int `json:"-" dispatch:"private"`
	rows    []agentsListingRow
	objects []byte

	namedOnce sync.Once
	named     map[string][]int
}

type agentsListingRow struct {
	slot    int
	session int
	end     int
}

func (l *AgentsListing) RoleProjects(sessions []envoy.Session) map[string][]int {
	l.namedOnce.Do(func() { l.named = SessionsByRoleProject(sessions) })
	return l.named
}

func (l *AgentsListing) Built(sessions []envoy.Session) error {
	l.once.Do(func() { l.err = l.build(sessions) })
	return l.err
}

func (l *AgentsListing) build(sessions []envoy.Session) error {
	order := make([]int, len(sessions))
	for index := range order {
		order[index] = index
	}
	slices.SortFunc(order, func(left, right int) int {
		return cmp.Or(
			cmp.Compare(sessions[right].LastSeen, sessions[left].LastSeen),
			strings.Compare(sessions[left].SessionID, sessions[right].SessionID),
			cmp.Compare(left, right),
		)
	})

	l.IDs = make([]string, 0, len(sessions))
	l.Slots = make(map[string]int, len(sessions))
	l.rows = make([]agentsListingRow, len(order))
	var objects bytes.Buffer
	encoder := json.NewEncoder(&objects)
	var session envoy.Session
	for position, index := range order {
		session = sessions[index]
		if err := encodeListedSession(&objects, encoder, &session); err != nil {
			return err
		}
		slot, listed := l.Slots[session.SessionID]
		if !listed {
			slot = len(l.IDs)
			l.Slots[session.SessionID] = slot
			l.IDs = append(l.IDs, session.SessionID)
		}
		l.rows[position] = agentsListingRow{slot: slot, session: index, end: objects.Len()}
	}
	l.objects = objects.Bytes()
	return nil
}

func encodeListedSession(objects *bytes.Buffer, encoder *json.Encoder, session *envoy.Session) error {
	*session = HostedSession(*session)
	if err := encoder.Encode(session); err != nil {
		return fmt.Errorf("encode session %q of the agents list: %w", session.SessionID, err)
	}
	objects.Truncate(objects.Len() - len("}\n"))
	return nil
}

func (l *AgentsListing) WithoutRolesNaming(sessions []envoy.Session, projects []string, seen []bool) (map[int][]byte, error) {
	if len(projects) == 0 {
		return nil, nil
	}
	shorter := map[int][]byte{}
	named := l.RoleProjects(sessions)
	for _, project := range projects {
		for _, index := range named[project] {
			if _, done := shorter[index]; done || seen != nil && !seen[l.Slots[sessions[index].SessionID]] {
				continue
			}
			session := sessions[index]
			session.Roles = RolesNamingNoneOf(session.Roles, projects)
			var object bytes.Buffer
			if err := encodeListedSession(&object, json.NewEncoder(&object), &session); err != nil {
				return nil, err
			}
			shorter[index] = object.Bytes()
		}
	}
	return shorter, nil
}

type ListedActivity struct {
	OpenAsks     int       `json:"-" dispatch:"private"`
	LastActivity time.Time `json:"-" dispatch:"private"`
	Active       bool      `json:"-" dispatch:"private"`
}

var agentsListWriters = sync.Pool{New: func() any { return bufio.NewWriterSize(nil, 64<<10) }}

func (l *AgentsListing) Write(w http.ResponseWriter, activity []ListedActivity, seen []bool, shorter map[int][]byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	out := agentsListWriters.Get().(*bufio.Writer)
	out.Reset(w)
	defer func() {
		out.Reset(nil)
		agentsListWriters.Put(out)
	}()
	counts := make([]byte, 0, 96)
	_ = out.WriteByte('[')
	start := 0
	wrote := false
	for _, row := range l.rows {
		object := l.objects[start:row.end]
		start = row.end
		if seen != nil && !seen[row.slot] {
			continue
		}
		if own, held := shorter[row.session]; held {
			object = own
		}
		if wrote {
			_ = out.WriteByte(',')
		}
		wrote = true
		_, _ = out.Write(object)
		kept := activity[row.slot]
		counts = strconv.AppendInt(append(counts[:0], `,"open_asks":`...), int64(kept.OpenAsks), 10)
		counts = append(counts, `,"last_activity":`...)
		if kept.Active {
			counts = append(kept.LastActivity.UTC().AppendFormat(append(counts, '"'), time.RFC3339Nano), '"')
		} else {
			counts = append(counts, "null"...)
		}
		counts = append(counts, '}')
		if _, err := out.Write(counts); err != nil {
			break
		}
	}
	_, _ = out.WriteString("]\n")
	if err := out.Flush(); err != nil {
		slog.Warn("dispatch: write json failed", "error", err)
	}
}
