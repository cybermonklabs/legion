package main

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

func TestARowFromBeforeTheIssuerColumnKeepsItsFirstIssuer(t *testing.T) {
	t.Parallel()
	const (
		oldLogin = "system:serviceaccount:legion-system:legion-daemon-old"
		newLogin = "system:serviceaccount:legion-system:legion-daemon-new"
		podUID   = "pod-of-the-old-login"
	)
	ctx := context.Background()
	databaseURL := storetest.URL(t)
	binary, giveUp := brokerGivingUp(t)
	a, b := oidctest.New(t), oidctest.New(t)
	aKey := a.PublishKey(t, "a-key")
	b.PublishKey(t, "b-key")
	env := func(issuers string) []string {
		return namedIssuersEnv(t, databaseURL, issuers,
			"BROKER_SERVICE_LOGINS="+namedService+"="+oldLogin+" "+namedService+"="+newLogin, giveUp)
	}
	stop := func(broker *brokerProcess) {
		t.Helper()
		broker.Terminate(t)
		if err := broker.AwaitExit(t); err != nil {
			t.Fatalf("the broker's exit = %v, want a clean one:\n%s", err, broker.Log())
		}
	}

	broker := startBroker(t, brokerOptions{Binary: binary, Env: env(bothIssuers(a, b))})
	client := namedClient{t: t, base: "http://" + broker.Addr}
	got, old := client.tokenLogin(clusterToken(t, a, aKey, oldLogin, ""), proofKey(t))
	if got.status != http.StatusOK || old.credentialID == "" {
		t.Fatalf("the old account's token login of A answered %s, want 200 with a credential", got)
	}
	got, oldPod := client.enroll(old, podUID, clusterToken(t, a, aKey, namedWorker, podUID))
	if got.status != http.StatusCreated || oldPod.enrollmentID == "" {
		t.Fatalf("the old account's pod's enrollment answered %s, want 201 with an enrollment", got)
	}
	stop(broker)
	db := connectToBroker(t, databaseURL)
	for _, row := range []struct{ table, id string }{
		{"launcher_credentials", old.credentialID},
		{"enrollments", oldPod.enrollmentID},
	} {
		written, err := db.Exec(ctx, `update `+row.table+` set issuer = null where id = $1 and issuer = $2`, row.id, a.URL())
		if err != nil || written.RowsAffected() != 1 {
			t.Fatalf("take the issuer off %s row %s: %d rows, %v; want the one row, recording A's URL", row.table, row.id, written.RowsAffected(), err)
		}
	}
	googleID := uuid.NewString()
	if _, err := db.Exec(ctx, `insert into launcher_credentials (id, service, host, key_thumbprint, public_jwk, subject, expires_at)
		values ($1, 'example-fleet', 'example-host', $2, '{}', $3, now() + interval '1 hour')`,
		googleID, uuid.NewString(), google.MachineSubject(google.Identity{Account: "fleet@example-project.iam.gserviceaccount.com"}, "machine-key")); err != nil {
		t.Fatalf("insert a Google machine's credential: %v", err)
	}
	recordsIssuers := func(prefix string) {
		t.Helper()
		for _, row := range []struct {
			name, table, id string
			want            *string
		}{
			{"the old credential records A's URL", "launcher_credentials", old.credentialID, new(a.URL())},
			{"the old pod's enrollment records A's URL", "enrollments", oldPod.enrollmentID, new(a.URL())},
			{"the Google machine's credential records none", "launcher_credentials", googleID, nil},
		} {
			t.Run(prefix+row.name, func(t *testing.T) {
				if issuer := issuerOf(t, db, row.table, row.id); !reflect.DeepEqual(issuer, row.want) {
					t.Fatalf("it records %s", printedIssuer(issuer))
				}
			})
		}
	}

	broker = startBroker(t, brokerOptions{Binary: binary, Env: env(bothIssuers(a, b))})
	client = namedClient{t: t, base: "http://" + broker.Addr}
	recordsIssuers("after a boot with A first, ")
	t.Run("the boot logs one line naming A, one credential and one enrollment", func(t *testing.T) {
		want := map[string]any{"name": "a", "url": a.URL(), "credentials": 1, "enrollments": 1}
		if found := recordsWith(broker.Boot, issuerRecordedMessage, want); len(found) != 1 {
			t.Fatalf("the boot log holds %d lines %q carrying %v, want one:\n%s", len(found), issuerRecordedMessage, want, broker.Boot)
		}
	})
	got, made := client.tokenLogin(clusterToken(t, a, aKey, newLogin, ""), proofKey(t))
	if got.status != http.StatusOK || made.credentialID == "" {
		t.Fatalf("the new account's token login of A answered %s, want 200 with a credential", got)
	}
	expect(t, "before the restart, ", []namedRoute{
		{"the old credential authenticates", func() reply { return client.authenticates(old) }, http.StatusNoContent, ""},
		{"the credential this broker made from A's token authenticates", func() reply { return client.authenticates(made) }, http.StatusNoContent, ""},
	})
	stop(broker)

	broker = startBroker(t, brokerOptions{Binary: binary, Env: env("b=" + b.URL() + ",a=" + a.URL())})
	client = namedClient{t: t, base: "http://" + broker.Addr}
	expect(t, "after a restart with B first, ", []namedRoute{
		{"the old credential is refused", func() reply { return client.authenticates(old) }, http.StatusUnauthorized, "LAUNCHER_INVALID"},
		{"the credential this broker made from A's token is refused", func() reply { return client.authenticates(made) }, http.StatusUnauthorized, "LAUNCHER_INVALID"},
	})
	recordsIssuers("after a restart with B first, ")
}

func issuerOf(t *testing.T, db *pgx.Conn, table, id string) *string {
	t.Helper()
	var issuer *string
	if err := db.QueryRow(context.Background(), `select issuer from `+table+` where id = $1`, id).Scan(&issuer); err != nil {
		t.Fatalf("read the issuer of %s row %s: %v", table, id, err)
	}
	return issuer
}

func printedIssuer(issuer *string) string {
	if issuer == nil {
		return "no issuer"
	}
	return `the issuer "` + *issuer + `"`
}
