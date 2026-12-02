package projectaccess_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
)

// TestDeveloperBoxAsOfRefusesAProjectClosedToDeveloperBoxes checks that the real client decodes
// Dispatch's word for a closing or private project and reads the absent key as false. Only
// DeveloperBoxAsOf refuses a visible project on that word. It never uses the word to refuse a
// project its person cannot see.
func TestDeveloperBoxAsOfRefusesAProjectClosedToDeveloperBoxes(t *testing.T) {
	const carol, alice = "carol@example.com", "alice@example.com"
	client := clientOf(projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PUB":   {Visibility: "public", Owner: carol},
		"OTHER": {Visibility: "public", Owner: carol},
		"CLOSE": {Visibility: "public", Owner: carol, ClosedToDeveloperBoxes: true},
		"PRIV":  {Visibility: "private", Owner: carol, ClosedToDeveloperBoxes: true},
	}, map[string]string{carol: projectaccess.MemberFull}))
	ctx := t.Context()
	var oldest time.Time
	for _, row := range []struct {
		key    string
		closed bool
	}{{"PUB", false}, {"OTHER", false}, {"CLOSE", true}, {"PRIV", true}} {
		answer, err := client.Access(ctx, row.key, carol)
		if err != nil {
			t.Fatal(err)
		}
		if answer.ClosedToDeveloperBoxes != row.closed {
			t.Fatalf("Access(%s).ClosedToDeveloperBoxes = %v, want %v", row.key, answer.ClosedToDeveloperBoxes, row.closed)
		}
		if !row.closed {
			oldest = projectaccess.Oldest(oldest, answer.AskedAt)
		}
	}
	if asked, err := projectaccess.DeveloperBoxAsOf(ctx, client, carol, []string{"OTHER", "PUB"}); err != nil || asked.IsZero() || !asked.Equal(oldest) {
		t.Fatalf("DeveloperBoxAsOf(carol, OTHER PUB) = %v, %v; want a pass at %v", asked, err, oldest)
	}
	for _, row := range []struct {
		projects []string
		closed   string
	}{
		{[]string{"PUB", "CLOSE", "PRIV"}, "CLOSE"},
		{[]string{"PRIV", "CLOSE", "PUB"}, "PRIV"},
	} {
		_, err := projectaccess.DeveloperBoxAsOf(ctx, client, carol, row.projects)
		var refused *projectaccess.ClosedError
		if !errors.Is(err, projectaccess.ErrClosed) || !errors.As(err, &refused) || refused.Project != row.closed {
			t.Fatalf("DeveloperBoxAsOf(carol, %v) = %v, want ErrClosed naming %s", row.projects, err, row.closed)
		}
	}
	_, err := projectaccess.DeveloperBoxAsOf(ctx, client, alice, []string{"PRIV"})
	var unseen *projectaccess.NotVisibleError
	if !errors.As(err, &unseen) || unseen.Project != "PRIV" || !errors.Is(err, projectaccess.ErrNotVisible) || errors.Is(err, projectaccess.ErrClosed) {
		t.Fatalf("DeveloperBoxAsOf(alice, PRIV) = %v, want ErrNotVisible naming PRIV and not ErrClosed", err)
	}
	if err := projectaccess.Visible(ctx, client, carol, []string{"CLOSE", "PRIV"}); err != nil {
		t.Fatalf("Visible(carol, CLOSE PRIV) = %v, want a pass", err)
	}
}
