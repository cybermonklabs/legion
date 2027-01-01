package access

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestTheSlackChannelsColumnRefusesABadList(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	seventeen := make([]string, 17)
	for index := range seventeen {
		seventeen[index] = "C0000000" + string(rune('A'+index))
	}
	for _, refused := range []struct {
		name     string
		channels []string
	}{
		{"seventeen ids", seventeen},
		{"a lowercase id", []string{"c012345678"}},
		{"an id of another shape", []string{"#general"}},
		{"an id longer than Slack's", []string{"C" + strings.Repeat("A", 21)}},
	} {
		_, err := database.Pool.Exec(ctx, `update projects set slack_channels = $2 where key = $1`, "PUB", refused.channels)
		if !isCheckViolation(err) {
			t.Errorf("%s: update = %v, want check_violation (%s)", refused.name, err, pgerrcode.CheckViolation)
		}
	}
	if _, err := database.Pool.Exec(ctx, `update projects set slack_channels = $2 where key = $1`,
		"PUB", []string{"C012345678", "GABCDEFGH1"}); err != nil {
		t.Fatalf("two good ids: %v", err)
	}
	if got := slackChannelsOf(t, database.Pool, "PUB"); !slices.Equal(got, []string{"C012345678", "GABCDEFGH1"}) {
		t.Fatalf("stored channels = %v, want the two written", got)
	}
}

func isCheckViolation(err error) bool {
	return store.ReadSQLState(err).Is(pgerrcode.CheckViolation)
}

func slackChannelsOf(t *testing.T, q store.Queryer, key string) []string {
	t.Helper()
	var channels []string
	if err := q.QueryRow(context.Background(), `select slack_channels from projects where key = $1`, key).Scan(&channels); err != nil {
		t.Fatalf("read %s's channels: %v", key, err)
	}
	return channels
}
