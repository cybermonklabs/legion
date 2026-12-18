package outbox_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The registry's tests use two real kinds, a notice and a controller notice: the payload type is
// sealed in record (record.OutboxPayload), so no test can declare a kind of its own.
func runs(context.Context, record.OutboxRow, record.Notice, struct{}) error { return nil }

func noticeEntry(execute func(context.Context, record.OutboxRow, record.Notice, struct{}) error) outbox.Entry {
	return outbox.Describe(outbox.Descriptor[record.Notice, struct{}]{Execute: execute})
}

func controllerEntry() outbox.Entry {
	return outbox.Describe(outbox.Descriptor[record.ControllerNotice, struct{}]{
		Execute: func(context.Context, record.OutboxRow, record.ControllerNotice, struct{}) error { return nil },
	})
}

func TestARegistryRefusesAKindWithNoDescriptorOrTwo(t *testing.T) {
	t.Parallel()
	both := []record.OutboxKind{record.OutboxKindNotice, record.OutboxKindControllerNotice}
	for _, tc := range []struct {
		name    string
		kinds   []record.OutboxKind
		entries []outbox.Entry
		want    error
		names   record.OutboxKind
	}{
		{"a kind with no descriptor", both, []outbox.Entry{noticeEntry(runs)}, outbox.ErrNoDescriptor, record.OutboxKindControllerNotice},
		{"a kind with two descriptors", both, []outbox.Entry{noticeEntry(runs), controllerEntry(), noticeEntry(runs)}, outbox.ErrTwoDescriptors, record.OutboxKindNotice},
		{"a descriptor with no executor", both, []outbox.Entry{noticeEntry(nil), controllerEntry()}, outbox.ErrNoExecutor, record.OutboxKindNotice},
		{"a descriptor of a kind the outbox does not run", []record.OutboxKind{record.OutboxKindNotice}, []outbox.Entry{noticeEntry(runs), controllerEntry()}, outbox.ErrUnknownKind, record.OutboxKindControllerNotice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			registry, err := outbox.NewRegistry(tc.kinds, tc.entries...)
			if registry != nil || !errors.Is(err, tc.want) || !strings.Contains(fmt.Sprint(err), string(tc.names)) {
				t.Fatalf("NewRegistry = %v, %v; want no registry and %v naming %s", registry, err, tc.want, tc.names)
			}
		})
	}
	if _, err := outbox.NewRegistry(both, noticeEntry(runs), controllerEntry()); err != nil {
		t.Fatalf("NewRegistry of one descriptor for each kind = %v, want a registry", err)
	}
}

// A validator that finds the row no longer owed finishes it without its executor and says why; one
// that fails runs no executor either and hands its failure back; one that passes hands its read to
// the executor, which acts on that read and not on a second one.
func TestADroppedRowRunsNoExecutor(t *testing.T) {
	t.Parallel()
	row, err := record.NewOutboxRow("TEST-1", record.Notice{Kind: "pr-blocked", Role: "architect"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	row.Kind = record.OutboxKindNotice
	failed := errors.New("the read failed")
	for _, tc := range []struct {
		name    string
		verdict outbox.Verdict
		err     error
		read    string
	}{
		{name: "dropped", verdict: outbox.Verdict{Drop: "no longer owed"}},
		{name: "failed", err: failed},
		{name: "owed", read: "the validator's read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var executed []string
			entry := outbox.Describe(outbox.Descriptor[record.Notice, string]{
				Validate: func(context.Context, record.OutboxRow, record.Notice) (string, outbox.Verdict, error) {
					return tc.read, tc.verdict, tc.err
				},
				Execute: func(_ context.Context, _ record.OutboxRow, _ record.Notice, read string) error {
					executed = append(executed, read)
					return nil
				},
			})
			registry, err := outbox.NewRegistry([]record.OutboxKind{record.OutboxKindNotice}, entry)
			if err != nil {
				t.Fatal(err)
			}
			dropped, err := registry.Run(context.Background(), row)
			switch {
			case dropped != tc.verdict.Drop || !errors.Is(err, tc.err) || (tc.err == nil && err != nil):
				t.Fatalf("Run = %q, %v; want %q, %v", dropped, err, tc.verdict.Drop, tc.err)
			case tc.read == "" && len(executed) != 0:
				t.Fatalf("the executor ran with %q, want it never run", executed)
			case tc.read != "" && (len(executed) != 1 || executed[0] != tc.read):
				t.Fatalf("the executor ran with %q, want once with the validator's read %q", executed, tc.read)
			}
		})
	}
}

// A wait is a wait, a failure the row's own kind refuses for good is permanent, a refusal wins
// over a wait that wraps it, and any other failure is retried. Another kind's refusal is not this
// kind's. The registry names the GitHub budgets and the route wait each kind declares.
func TestTheClassKeepsWaitsAndEachKindsRefusal(t *testing.T) {
	t.Parallel()
	refused := errors.New("refused for good")
	entry := outbox.Describe(outbox.Descriptor[record.Notice, struct{}]{
		Execute: runs,
		Retry: outbox.Retry{
			Permanent: func(err error) bool { return errors.Is(err, refused) },
			Budgets:   []githubrest.Budget{githubrest.BudgetCore},
			RouteWait: true,
		},
	})
	registry, err := outbox.NewRegistry([]record.OutboxKind{record.OutboxKindNotice, record.OutboxKindControllerNotice}, entry, controllerEntry())
	if err != nil {
		t.Fatal(err)
	}
	notice, controller := record.OutboxRow{Kind: record.OutboxKindNotice}, record.OutboxRow{Kind: record.OutboxKindControllerNotice}
	for _, tc := range []struct {
		name string
		row  record.OutboxRow
		err  error
		want outbox.Class
	}{
		{"no failure", notice, nil, 0},
		{"a wait", notice, wait.Errorf("held"), outbox.Waiting},
		{"a wait that names its moment", notice, wait.Until(time.Now().Add(time.Minute), "held"), outbox.Waiting},
		{"the kind's refusal", notice, fmt.Errorf("publish: %w", refused), outbox.Permanent},
		{"a wait that wraps the kind's refusal", notice, wait.Errorf("held: %w", refused), outbox.Permanent},
		{"any other failure", notice, errors.New("down"), outbox.Retryable},
		{"another kind's refusal", controller, refused, outbox.Retryable},
	} {
		if got := registry.Classify(tc.row, tc.err); got != tc.want {
			t.Errorf("%s: Classify(%s, %v) = %d, want %d", tc.name, tc.row.Kind, tc.err, got, tc.want)
		}
	}
	if got := registry.Budgets(record.OutboxKindNotice); len(got) != 1 || got[0] != githubrest.BudgetCore {
		t.Errorf("Budgets(notice) = %v, want the core budget", got)
	}
	if got := registry.Budgets(record.OutboxKindControllerNotice); len(got) != 0 {
		t.Errorf("Budgets(controller_notice) = %v, want none", got)
	}
	if !registry.RouteWait(record.OutboxKindNotice) || registry.RouteWait(record.OutboxKindControllerNotice) {
		t.Errorf("RouteWait(notice), RouteWait(controller_notice) = %t, %t; want true, false",
			registry.RouteWait(record.OutboxKindNotice), registry.RouteWait(record.OutboxKindControllerNotice))
	}
}
