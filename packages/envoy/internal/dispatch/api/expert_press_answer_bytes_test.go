package api

import (
	"bytes"
	_ "embed"
	"flag"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Each case's response_body as the server at the case's head answered it, including its final
// newline. Only the generated UUID and timestamp strings are marked for substitution.
//
//go:embed testdata/expert_press_baseline.json
var expertPressBaselineJSON []byte

var expertPressDropClaimant = flag.Bool("expert-press-drop-claimant", false,
	"negative control: remove claimant from the real cookie-get-ask response before comparing its bytes")

// expertPressListFields is the generated fields of issueKey's comment list, row by row in the
// order the stored rows sort in: each row's id, its ask's id where it replies to an ask, and its
// creation time.
func expertPressListFields(t *testing.T, database *store.Store, issueKey string) []expertPressGenerated {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select id::text, ask_id::text, created_at from comments where issue_key = $1 order by created_at, id
	`, issueKey)
	if err != nil {
		t.Fatalf("read the list's comments: %v", err)
	}
	defer rows.Close()
	var fields []expertPressGenerated
	for index := 0; rows.Next(); index++ {
		var id string
		var askID *string
		var created time.Time
		if err := rows.Scan(&id, &askID, &created); err != nil {
			t.Fatalf("read the list's comments: %v", err)
		}
		prefix := strconv.Itoa(index) + "."
		fields = append(fields, expertPressUUID(t, prefix+"id", id))
		if askID != nil {
			fields = append(fields, expertPressUUID(t, prefix+"ask_id", *askID))
		}
		fields = append(fields, expertPressTime(t, prefix+"created_at", created))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the list's comments: %v", err)
	}
	return fields
}

// expertPressAnsweredAt is the time of the ask's newest answer, as the committed ask.answered event
// that recorded it holds it.
func expertPressAnsweredAt(t *testing.T, database *store.Store, issueKey, askID string) time.Time {
	t.Helper()
	var at string
	if err := database.Pool.QueryRow(t.Context(), `
		select payload #>> '{answer,at}' from events
		where type = 'ask.answered' and issue_key = $1 and payload->>'id' = $2
		order by id desc limit 1
	`, issueKey, askID).Scan(&at); err != nil {
		t.Fatalf("read the committed answer's time: %v", err)
	}
	answeredAt, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		t.Fatalf("parse the committed answer's time: %v", err)
	}
	return answeredAt
}

func expertPressCommentFields(t *testing.T, database *store.Store, issueKey, body, prefix string) []expertPressGenerated {
	t.Helper()
	var id string
	var created time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		select id::text, created_at from comments where issue_key = $1 and body = $2 and author->>'id' = $3
	`, issueKey, body, signedInLogin).Scan(&id, &created); err != nil {
		t.Fatalf("read the stored comment %q: %v", body, err)
	}
	return []expertPressGenerated{
		expertPressUUID(t, prefix+"id", id),
		expertPressTime(t, prefix+"created_at", created),
	}
}

type expertPressGenerated struct{ field, value string }

func expertPressUUID(t *testing.T, field, value string) expertPressGenerated {
	t.Helper()
	id, err := uuid.Parse(value)
	if err != nil || id.Version() != 4 || id.Variant() != uuid.RFC4122 || id.String() != value {
		t.Fatalf("stored %s = %q, want a canonical v4 UUID", field, value)
	}
	return expertPressGenerated{field, value}
}

func expertPressTime(t *testing.T, field string, value time.Time) expertPressGenerated {
	t.Helper()
	if value.IsZero() || value.Year() < 1 || value.Year() > 9999 {
		t.Fatalf("stored %s = %s, want a nonzero RFC3339 timestamp", field, value)
	}
	return expertPressGenerated{field, value.UTC().Format(time.RFC3339Nano)}
}

// expertPressWireBaseline is each case's captured response and, under the same name, the head of
// the server that answered it.
type expertPressWireBaseline struct {
	Heads map[string]string `json:"heads"`
	Cases map[string]string `json:"cases"`
}

func (baseline expertPressWireBaseline) require(t *testing.T, name string, got []byte, fields ...expertPressGenerated) {
	t.Helper()
	want, found := baseline.Cases[name]
	if !found {
		t.Fatalf("pre-change baseline has no case %q", name)
	}
	head, found := baseline.Heads[name]
	if !found {
		t.Fatalf("pre-change baseline names no head for case %q", name)
	}
	// Replace only the captured fixture's named string values. The live body is never
	// decoded or rewritten for the comparison, so aliases, order and escaping all matter.
	var bound strings.Builder
	bound.Grow(len(want))
	for _, field := range fields {
		marker := `"<generated:` + field.field + `>"`
		before, after, found := strings.Cut(want, marker)
		if !found {
			t.Fatalf("baseline is missing %s in capture order", marker)
		}
		bound.WriteString(before)
		bound.WriteByte('"')
		bound.WriteString(field.value)
		bound.WriteByte('"')
		want = after
	}
	bound.WriteString(want)
	want = bound.String()
	if strings.Contains(want, "<generated:") {
		t.Fatal("baseline has an unbound generated field")
	}
	if !bytes.Equal(got, []byte(want)) {
		at := 0
		for at < min(len(got), len(want)) && got[at] == want[at] {
			at++
		}
		start := max(0, at-40)
		t.Errorf("response differs from pre-change %s at byte %d (got %d bytes, want %d)\n got: %.160q\nwant: %.160q",
			head, at, len(got), len(want), got[start:], want[start:])
	}
}
