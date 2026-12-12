package awstest

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
	"github.com/aws/smithy-go"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	awsstore "github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
)

const standPrefix = "example/agent-secrets/"

func standRig(t *testing.T, local *Local) (*ReadStand, awsstore.Store, *secretsmanager.Client) {
	t.Helper()
	// SignInOnly supplies synthetic static keys and isolated files. Also clear
	// every inherited AWS setting, including region, endpoint-ignore and FIPS
	// switches, so none can redirect these real SDK requests off loopback.
	for _, variable := range os.Environ() {
		if name, _, _ := strings.Cut(variable, "="); strings.HasPrefix(name, "AWS_") {
			t.Setenv(name, "")
		}
	}
	SignInOnly(t)
	s, err := NewReadStand(local)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_ENDPOINT_URL_SECRETS_MANAGER", s.URL())
	// An unexpected alias lookup must fail here, never reach real KMS.
	t.Setenv("AWS_ENDPOINT_URL_KMS", s.URL())
	cfg, err := (awsstore.Backend{}).ParseConfig(standPrefix, func(name string) string {
		if name == "BROKER_SECRETS_KMS_KEY_ARN" {
			return KeyARN
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	opened, err := (awsstore.Backend{}).OpenStore(t.Context(), cfg, secretstore.OpenEnv{})
	if err != nil {
		t.Fatal(err)
	}
	store, ok := opened.Store.(awsstore.Store)
	if !ok || opened.Credentials != "aws-sdk" {
		t.Fatalf("OpenStore returned %T with credentials %q", opened.Store, opened.Credentials)
	}
	client, ok := store.Client.(*secretsmanager.Client)
	if !ok || aws.ToString(client.Options().BaseEndpoint) != s.URL() {
		t.Fatalf("OpenStore did not select its Secrets Manager SDK client at the stand endpoint")
	}
	host, port, err := net.SplitHostPort(strings.TrimPrefix(s.URL(), "http://"))
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() || port == "0" || port == "" {
		t.Fatalf("stand URL %q is not an allocated loopback listener: %v", s.URL(), err)
	}
	return s, store, client
}

func standContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func standGate(t *testing.T, s *ReadStand, operation ReadOperation, target string) *ReadGate {
	t.Helper()
	gate, err := s.Arm(operation, target)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gate.Release)
	return gate
}

func standEntered(t *testing.T, ctx context.Context, gate *ReadGate) ReadEvent {
	t.Helper()
	event, err := gate.WaitEntered(ctx)
	if err != nil {
		t.Fatalf("gate entry: %v", err)
	}
	return event
}

func standReceive[T any](t *testing.T, ctx context.Context, ch <-chan T) T {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-ctx.Done():
		t.Fatalf("waiting for stand/SDK completion: %v", ctx.Err())
		var zero T
		return zero
	}
}

type standAnswer struct {
	list  []secretstore.Listing
	value string
	err   error
}

func standCall(ctx context.Context, store awsstore.Store, operation ReadOperation, target string) standAnswer {
	var result standAnswer
	switch operation {
	case ListSecrets:
		result.list, result.err = store.List(ctx, target, secretstore.ReadOptions{Versions: true})
	case DescribeSecret:
		var listing secretstore.Listing
		listing, result.err = store.Describe(ctx, target, secretstore.ReadOptions{Versions: true})
		if result.err == nil {
			result.list = []secretstore.Listing{listing}
		}
	case GetSecretValue:
		result.value, result.err = store.Read(ctx, target, secretstore.ReadOptions{})
	}
	return result
}

func standStart(ctx context.Context, store awsstore.Store, operation ReadOperation, target string) <-chan standAnswer {
	answer := make(chan standAnswer, 1)
	go func() { answer <- standCall(ctx, store, operation, target) }()
	return answer
}

func standOrder(t *testing.T, events []ReadEvent, sequence uint64, phase string) int {
	t.Helper()
	for i, event := range events {
		if event.Order != uint64(i+1) {
			t.Fatalf("event order %d at position %d", event.Order, i)
		}
		if event.Sequence == sequence && event.Phase == phase {
			return i
		}
	}
	t.Fatalf("request %d has no %s event: %+v", sequence, phase, events)
	return -1
}

func TestReadStandReturnsFrozenAnswersWhileNewRequestsOvertake(t *testing.T) {
	// Not parallel: SignInOnly and the endpoint selection change process environment.
	const name = standPrefix + "frozen"
	for _, operation := range []ReadOperation{ListSecrets, DescribeSecret, GetSecretValue} {
		for _, initial := range []string{"present", "absent", "deleting"} {
			if initial == "deleting" && operation != GetSecretValue {
				continue
			}
			t.Run(string(operation)+"/"+initial, func(t *testing.T) {
				ctx := standContext(t)
				old := Secret("FROZEN", "shared", "agent", "synthetic-old-value")
				old.CreatedAt = aws.Time(time.Unix(1700000000, 125000000).UTC())
				local := NewLocal()
				if initial != "absent" {
					if initial == "deleting" {
						old.DeletedAt = aws.Time(time.Unix(1700000100, 0).UTC())
					}
					local.Put(old)
				}
				s, store, _ := standRig(t, local)
				target := name
				if operation == ListSecrets {
					target = standPrefix
				} else if operation == GetSecretValue {
					target = ARN(name)
				}
				gate := standGate(t, s, operation, target)
				pending := standStart(ctx, store, operation, target)
				entry := standEntered(t, ctx, gate)
				if entry.Operation != operation || entry.Target != target || entry.Phase != "entered" || !entry.Gated {
					t.Fatalf("entry does not identify its HTTP request: %+v", entry)
				}
				newSecret := Secret("FROZEN", "shared", "human", "synthetic-new-value")
				newSecret.CreatedAt = aws.Time(time.Unix(1800000000, 500000000).UTC())
				// Put must finish while the old request is held. A handler retaining
				// Local's mutex across its wait makes this fail at the same guard.
				mutated := make(chan struct{})
				go func() { local.Put(newSecret); close(mutated) }()
				standReceive(t, ctx, mutated)
				fresh := standReceive(t, ctx, standStart(ctx, store, operation, target))
				if fresh.err != nil {
					t.Fatalf("overtaking request: %v", fresh.err)
				}
				if operation == GetSecretValue {
					if fresh.value != newSecret.Value {
						t.Fatal("overtaking SDK read did not consume the new value")
					}
				} else if len(fresh.list) != 1 || fresh.list[0].Tags["tier"] != "human" || !fresh.list[0].Created.Equal(*newSecret.CreatedAt) || fresh.list[0].Version == "" {
					t.Fatalf("overtaking metadata = %+v", fresh.list)
				}
				select {
				case <-pending:
					t.Fatal("old SDK call completed before release")
				default:
				}
				gate.Release()
				gate.Release()
				frozen := standReceive(t, ctx, pending)
				standReceive(t, ctx, gate.Done())
				if initial == "present" {
					if frozen.err != nil {
						t.Fatalf("frozen success: %v", frozen.err)
					}
					if operation == GetSecretValue {
						if frozen.value != old.Value {
							t.Fatal("released SDK read did not consume the old value")
						}
					} else if len(frozen.list) != 1 || frozen.list[0].Tags["tier"] != "agent" || !frozen.list[0].Created.Equal(*old.CreatedAt) || frozen.list[0].Version == fresh.list[0].Version {
						t.Fatalf("released metadata was not frozen: %+v", frozen.list)
					}
				} else if operation == ListSecrets {
					if frozen.err != nil || len(frozen.list) != 0 {
						t.Fatalf("frozen empty list = %+v, %v", frozen.list, frozen.err)
					}
				} else if !errors.Is(frozen.err, secretstore.ErrNotFound) {
					t.Fatalf("frozen absence/refusal = %v, want ErrNotFound", frozen.err)
				}
				wantCode := ""
				if initial == "absent" && operation != ListSecrets {
					wantCode = "ResourceNotFoundException"
				} else if initial == "deleting" {
					wantCode = "InvalidRequestException"
				}
				if entry.ErrorCode != wantCode {
					t.Fatalf("frozen entry error = %q, want %q", entry.ErrorCode, wantCode)
				}
				events := s.Events()
				arrival := standOrder(t, events, entry.Sequence, "arrived")
				entered := standOrder(t, events, entry.Sequence, "entered")
				overtook := standOrder(t, events, entry.Sequence+1, "completed")
				released := standOrder(t, events, entry.Sequence, "released")
				completed := standOrder(t, events, entry.Sequence, "completed")
				if !(arrival < entered && entered < overtook && overtook < released && released < completed) || events[released].Outcome != "released" || events[completed].Outcome != "written" {
					t.Fatalf("not a causal overtaking/release: %+v", events)
				}
				encoded, err := json.Marshal(events)
				if err != nil || strings.Contains(string(encoded), old.Value) || strings.Contains(string(encoded), newSecret.Value) || strings.Contains(string(encoded), "Authorization") {
					t.Fatal("events are not value/header-free metadata")
				}
				// Events is a copy, not a writable view of the recorder.
				events[0].Target = "changed-by-reader"
				if s.Events()[0].Target == "changed-by-reader" {
					t.Fatal("Events exposed its backing storage")
				}
			})
		}
	}
}

func TestReadStandSeparatesOperationsAndTargets(t *testing.T) {
	// Not parallel: SignInOnly and the endpoint selection change process environment.
	ctx := standContext(t)
	const a, b = standPrefix + "a/item", standPrefix + "b/item"
	aSecret, bSecret := Secret("A_ITEM", "shared", "agent", "synthetic-a"), Secret("B_ITEM", "shared", "agent", "synthetic-b")
	aSecret.Name, bSecret.Name = a, b
	local := NewLocal(aSecret, bSecret)
	s, store, _ := standRig(t, local)
	var gates []*ReadGate
	var pending []<-chan standAnswer
	var entries []ReadEvent
	for _, hold := range []struct {
		op     ReadOperation
		target string
	}{
		{ListSecrets, standPrefix + "a/"},
		{DescribeSecret, a},
		{GetSecretValue, ARN(a)},
	} {
		gate := standGate(t, s, hold.op, hold.target)
		gates = append(gates, gate)
		pending = append(pending, standStart(ctx, store, hold.op, hold.target))
		entries = append(entries, standEntered(t, ctx, gate))
		// These cross both operation and target boundaries. Earlier gates
		// remain held when each next gate enters.
		for _, call := range []struct {
			op     ReadOperation
			target string
		}{
			{ListSecrets, standPrefix + "b/"},
			{DescribeSecret, b},
			{GetSecretValue, ARN(b)},
		} {
			answer := standReceive(t, ctx, standStart(ctx, store, call.op, call.target))
			if answer.err != nil || (call.op == GetSecretValue && answer.value != "synthetic-b") || (call.op != GetSecretValue && (len(answer.list) != 1 || answer.list[0].ID != b)) {
				t.Fatalf("independent %s request failed: %+v", call.op, answer)
			}
		}
	}
	// The same target sent through another stand belongs to another broker.
	peer, peerStore, _ := standRig(t, local)
	if peer.URL() == s.URL() {
		t.Fatal("separate stands share a listener")
	}
	for _, call := range []struct {
		op     ReadOperation
		target string
	}{{ListSecrets, standPrefix + "a/"}, {DescribeSecret, a}, {GetSecretValue, ARN(a)}} {
		if answer := standReceive(t, ctx, standStart(ctx, peerStore, call.op, call.target)); answer.err != nil {
			t.Fatalf("peer stand was held by another stand's gate: %v", answer.err)
		}
	}
	// Release in reverse arrival order, then prove the event order records it.
	for i := len(gates) - 1; i >= 0; i-- {
		gates[i].Release()
		if answer := standReceive(t, ctx, pending[i]); answer.err != nil {
			t.Fatal(answer.err)
		}
		standReceive(t, ctx, gates[i].Done())
	}
	events := s.Events()
	readDone := standOrder(t, events, entries[2].Sequence, "completed")
	describeDone := standOrder(t, events, entries[1].Sequence, "completed")
	listDone := standOrder(t, events, entries[0].Sequence, "completed")
	if !(readDone < describeDone && describeDone < listDone) {
		t.Fatalf("reverse completion order not preserved: %+v", events)
	}
}

func TestReadStandCancellationAndShutdownReleaseGates(t *testing.T) {
	// Not parallel: SignInOnly and the endpoint selection change process environment.
	for _, operation := range []ReadOperation{ListSecrets, DescribeSecret, GetSecretValue} {
		for _, stop := range []string{"cancel", "close", "disarm"} {
			t.Run(string(operation)+"/"+stop, func(t *testing.T) {
				ctx := standContext(t)
				const name = standPrefix + "cancel"
				s, store, _ := standRig(t, NewLocal(Secret("CANCEL", "shared", "agent", "synthetic-cancel")))
				target := name
				if operation == ListSecrets {
					target = standPrefix
				}
				gate := standGate(t, s, operation, target)
				if stop == "disarm" {
					gate.Release()
					gate.Release()
					standReceive(t, ctx, gate.Done())
					if _, err := gate.WaitEntered(ctx); !errors.Is(err, net.ErrClosed) {
						t.Fatalf("disarmed entry wait = %v", err)
					}
					if answer := standReceive(t, ctx, standStart(ctx, store, operation, target)); answer.err != nil {
						t.Fatalf("disarmed gate held a later SDK request: %v", answer.err)
					}
					return
				}
				requestCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				pending := standStart(requestCtx, store, operation, target)
				entry := standEntered(t, ctx, gate)
				unused := standGate(t, s, operation, "not-requested")
				wantOutcome := "canceled"
				if stop == "cancel" {
					cancel()
				} else {
					wantOutcome = "closed"
					closed := make(chan struct{})
					go func() { s.Close(); s.Close(); close(closed) }()
					standReceive(t, ctx, closed)
					standReceive(t, ctx, unused.Done())
					if _, err := unused.WaitEntered(ctx); !errors.Is(err, net.ErrClosed) {
						t.Fatalf("unused shutdown gate wait = %v", err)
					}
					if _, err := s.Arm(operation, target); !errors.Is(err, net.ErrClosed) {
						t.Fatalf("Arm after Close = %v", err)
					}
				}
				answer := standReceive(t, ctx, pending)
				if answer.err == nil || (stop == "cancel" && !errors.Is(answer.err, context.Canceled)) {
					t.Fatalf("stopped SDK request = %v", answer.err)
				}
				standReceive(t, ctx, gate.Done())
				gate.Release()
				gate.Release()
				events := s.Events()
				released := standOrder(t, events, entry.Sequence, "released")
				completed := standOrder(t, events, entry.Sequence, "completed")
				if released >= completed || events[released].Outcome != wantOutcome || events[completed].Outcome != wantOutcome {
					t.Fatalf("stopped handler not causally completed: %+v", events)
				}
				if stop == "cancel" {
					if answer := standReceive(t, ctx, standStart(ctx, store, operation, target)); answer.err != nil {
						t.Fatalf("canceled gate captured another SDK request: %v", answer.err)
					}
				}
			})
		}
	}
}

func TestReadStandPreservesSDKMetadataAndMissingErrors(t *testing.T) {
	// Not parallel: SignInOnly and the endpoint selection change process environment.
	ctx := standContext(t)
	const name = standPrefix + "metadata"
	created := time.Unix(1700000000, 125000000).UTC()
	deleted := time.Unix(1700001000, 500000000).UTC()
	live := Secret("METADATA", "shared", "agent", "synthetic-metadata")
	live.CreatedAt = &created
	unfilled := Secret("UNFILLED", "shared", "agent", "")
	unfilled.Tags[secretstore.CreateLabel] = "true"
	deleting := Secret("DELETED", "shared", "agent", "synthetic-deleted")
	deleting.CreatedAt, deleting.DeletedAt = &created, &deleted
	local := NewLocal(live, unfilled, deleting, LocalSecret{Name: "other/outside", Value: "synthetic-outside"})
	s, store, client := standRig(t, local)
	listed, err := client.ListSecrets(ctx, &secretsmanager.ListSecretsInput{
		Filters: []types.Filter{{Key: types.FilterNameStringTypeName, Values: []string{standPrefix}}},
	})
	if err != nil || len(listed.SecretList) != 2 || listed.NextToken != nil {
		t.Fatalf("SDK ListSecrets = %+v, %v", listed, err)
	}
	var metadata types.SecretListEntry
	for _, entry := range listed.SecretList {
		if aws.ToString(entry.Name) == name {
			metadata = entry
		}
	}
	if aws.ToString(metadata.ARN) != ARN(name) || aws.ToString(metadata.KmsKeyId) != KeyARN || metadata.CreatedDate == nil || !metadata.CreatedDate.Equal(created) || !awsstore.HasCurrentVersion(metadata.SecretVersionsToStages) || !maps.Equal(awsstore.TagMap(metadata.Tags), live.Tags) {
		t.Fatalf("SDK list metadata lost wire fields: %+v", metadata)
	}
	described, err := client.DescribeSecret(ctx, &secretsmanager.DescribeSecretInput{SecretId: aws.String(ARN(name))})
	if err != nil || described.CreatedDate == nil || !described.CreatedDate.Equal(created) || !maps.EqualFunc(described.VersionIdsToStages, metadata.SecretVersionsToStages, slices.Equal[[]string]) || !maps.Equal(awsstore.TagMap(described.Tags), live.Tags) {
		t.Fatalf("SDK DescribeSecret lost its distinct version map/date/tags: %+v, %v", described, err)
	}
	for _, id := range []string{name, ARN(name)} {
		value, err := client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(id)})
		if err != nil || aws.ToString(value.Name) != name || aws.ToString(value.ARN) != ARN(name) || aws.ToString(value.SecretString) != live.Value {
			t.Fatalf("SDK GetSecretValue lost name/ARN/value: %v", err)
		}
	}
	listings, err := store.List(ctx, standPrefix, secretstore.ReadOptions{Versions: true, IncludeDeleted: true})
	if err != nil || len(listings) != 3 {
		t.Fatalf("adapter list including planned deletions = %+v, %v", listings, err)
	}
	for _, listing := range listings {
		onKey, keyErr := listing.OnKey(ctx)
		if keyErr != nil || !onKey || listing.Source != ARN(listing.ID) {
			t.Fatalf("adapter lost source/key metadata: %+v, %v", listing, keyErr)
		}
		if listing.ID == deleting.Name && (!listing.Deleted.Equal(deleted) || !listing.EarliestPurge.Equal(deleted.AddDate(0, 0, 7))) {
			t.Fatalf("adapter lost numeric deletion timestamp: %+v", listing)
		}
		if listing.ID == unfilled.Name && (!listing.Unfilled || listing.HasCurrentValue || listing.Version != "" || len(listing.Versions) != 0) {
			t.Fatalf("adapter invented a current version for an unfilled secret: %+v", listing)
		}
	}
	if _, err := store.Describe(ctx, deleting.Name, secretstore.ReadOptions{}); !errors.Is(err, secretstore.ErrNotFound) {
		t.Fatalf("adapter described a deletion as live: %v", err)
	}
	planned, err := store.Describe(ctx, deleting.Name, secretstore.ReadOptions{IncludeDeleted: true})
	if err != nil || !planned.Deleted.Equal(deleted) || !planned.Created.Equal(created) {
		t.Fatalf("adapter Describe lost numeric timestamps: %+v, %v", planned, err)
	}
	for _, operation := range []ReadOperation{DescribeSecret, GetSecretValue} {
		var err error
		if operation == DescribeSecret {
			_, err = client.DescribeSecret(ctx, &secretsmanager.DescribeSecretInput{SecretId: aws.String(standPrefix + "missing")})
		} else {
			_, err = client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(standPrefix + "missing")})
		}
		var missing *types.ResourceNotFoundException
		var call *smithy.OperationError
		if !errors.As(err, &missing) || missing.ErrorMessage() != "Secrets Manager can't find the specified secret." || !errors.As(err, &call) || call.OperationName != string(operation) {
			t.Fatalf("SDK did not classify %s's missing-secret wire error: %v", operation, err)
		}
		if result := standCall(ctx, store, operation, standPrefix+"missing"); !errors.Is(result.err, secretstore.ErrNotFound) {
			t.Fatalf("adapter %s missing error = %v", operation, result.err)
		}
	}
	_, err = client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(deleting.Name)})
	var refused *types.InvalidRequestException
	if !errors.As(err, &refused) || !strings.Contains(refused.ErrorMessage(), "marked for deletion") {
		t.Fatalf("SDK did not classify planned-deletion refusal: %v", err)
	}
	for _, id := range []string{unfilled.Name, deleting.Name} {
		if _, err := store.Read(ctx, ARN(id), secretstore.ReadOptions{}); !errors.Is(err, secretstore.ErrNotFound) {
			t.Fatalf("adapter read %s = %v, want ErrNotFound", id, err)
		}
	}
	for _, event := range s.Events() {
		if !slices.Contains([]ReadOperation{ListSecrets, DescribeSecret, GetSecretValue}, event.Operation) {
			t.Fatalf("unexpected operation reached the stand: %s", event.Operation)
		}
	}
	if _, err := s.Arm(ReadOperation("DeleteSecret"), name); err == nil {
		t.Fatal("stand armed an unsupported write operation")
	}
	if _, err := NewReadStand(nil); err == nil {
		t.Fatal("stand accepted no provider state")
	}
}
