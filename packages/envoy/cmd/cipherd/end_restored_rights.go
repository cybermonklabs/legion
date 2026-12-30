package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

const endRestoredRightsCommand = "end-restored-rights"

const noRevokedSignInsFlag = "no-revoked-signins"

const endRestoredRightsForm = endRestoredRightsCommand + " <file>|--" + noRevokedSignInsFlag

const endRestoredRightsUsage = "broker: usage: broker " + endRestoredRightsForm +
	", the file with the log lines \"" + signInRevokedMessage + "\" since the backup, one JSON object in each line, or the flag where the log has none"

const signInRevokedMessage = "person sign-in revocation relayed"

var keyThumbprint = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

func runEndRestoredRights(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("broker "+endRestoredRightsCommand, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, endRestoredRightsUsage) }
	none := flags.Bool(noRevokedSignInsFlag, false, "the log has no line on a revoked sign-in since the backup")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *none && flags.NArg() != 0 || !*none && flags.NArg() != 1 {
		flags.Usage()
		return 2
	}
	var log revokedSignIns
	if !*none {
		var err error
		if log, err = readRevokedSignIns(flags.Arg(0)); err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", endRestoredRightsCommand, err)
			return 2
		}
	}
	st, database, code := commandStore(ctx, endRestoredRightsCommand, stderr)
	if st == nil {
		return code
	}
	defer st.Close()
	ended, err := endRestoredRights(ctx, st, log.keys)
	var serving *enroll.StillServingError
	switch {
	case errors.As(err, &serving):
		fmt.Fprintf(stderr, "%s: %s: changed nothing: %s on it\n", endRestoredRightsCommand, database, counted(len(serving.Copies), "broker still counts as serving"))
		for _, c := range serving.Copies {
			fmt.Fprintf(stderr, "  %s, for another %s without a new beat\n", c.Process, c.Counts.Round(time.Millisecond))
		}
		fmt.Fprintf(stderr, "stop each broker on this database, wait for that time and run this again; a backup can hold a beat too, and then waiting is enough\n")
		return 1
	case store.IsUndefinedTable(err) || store.IsUndefinedColumn(err):
		fmt.Fprintf(stderr, "%s: %s: changed nothing: the database lacks what each one from migration 0065 on has, so its backup is too old for this command: %v\n", endRestoredRightsCommand, database, err)
		return 1
	case err != nil:
		fmt.Fprintf(stderr, "%s: %s: changed nothing: %v\n", endRestoredRightsCommand, database, err)
		return 1
	}
	for _, kind := range []struct {
		name  string
		ended int
	}{
		{"machine logins", ended.MachineLogins},
		{"person sign-ins", ended.SignIns},
		{"revoked sign-ins of the log that the database did not know", ended.UnknownKeys},
		{"tokens", ended.Tokens},
		{"enrollments", ended.Enrollments},
		{"approved secrets", ended.Grants},
		{"pending requests", ended.Requests},
		{"begun machine logins", ended.DeviceCodes},
		{"pod registrations", ended.PodSessions},
		{"pane registrations", ended.PaneSessions},
		{"actor bindings", ended.ActorBindings},
		{"browser sign-ins", ended.BrowserSessions},
		{"result grants", ended.ResultGrants},
	} {
		fmt.Fprintf(stdout, "%s: %d\n", kind.name, kind.ended)
	}
	if len(log.withoutKey) != 0 {
		fmt.Fprintf(stdout, "log lines without a thumbprint: %d\n", len(log.withoutKey))
		for _, person := range log.withoutKey {
			fmt.Fprintf(stdout, "  %s\n", person)
		}
	}
	return 0
}

func endRestoredRights(ctx context.Context, st *store.Store, revoked []enroll.RevokedKey) (ended enroll.RestoredRights, err error) {
	enrollments, err := enroll.New(&enroll.Service{Store: st}, requests.PendingEnder{})
	if err != nil {
		return enroll.RestoredRights{}, err
	}
	err = pgx.BeginTxFunc(ctx, st.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if ended, err = enrollments.EndRestoredRights(ctx, tx, revoked); err != nil {
			return err
		}
		return requests.RecordWriter{}.ExpireLogins(ctx, tx, time.Date(9999, time.January, 1, 0, 0, 0, 0, time.UTC))
	})
	return ended, err
}

type revokedSignIns struct {
	keys       []enroll.RevokedKey
	withoutKey []string
}

func readRevokedSignIns(path string) (read revokedSignIns, err error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return revokedSignIns{}, err
	}
	number := 0
	for line := range strings.Lines(string(content)) {
		number++
		if strings.TrimSpace(line) == "" {
			continue
		}
		var logged struct{ Message, Person, Thumbprint string }
		if err := json.Unmarshal([]byte(line), &logged); err != nil {
			return revokedSignIns{}, fmt.Errorf("%s: line %d is no JSON object of the broker's log: %w", path, number, err)
		}
		person := record.CanonicalLogin(logged.Person)
		switch {
		case logged.Message != signInRevokedMessage:
			return revokedSignIns{}, fmt.Errorf("%s: line %d has the message %q, want %q", path, number, logged.Message, signInRevokedMessage)
		case person == "":
			return revokedSignIns{}, fmt.Errorf("%s: line %d names no person", path, number)
		case logged.Thumbprint == "":
			read.withoutKey = append(read.withoutKey, person)
		case !keyThumbprint.MatchString(logged.Thumbprint):
			return revokedSignIns{}, fmt.Errorf("%s: line %d has the thumbprint %q, want the 43 characters of one", path, number, logged.Thumbprint)
		default:
			read.keys = append(read.keys, enroll.RevokedKey{Person: person, Thumbprint: logged.Thumbprint})
		}
	}
	if len(read.keys)+len(read.withoutKey) == 0 {
		return revokedSignIns{}, fmt.Errorf("%s holds no line; where the log has none since the backup, say so with --%s", path, noRevokedSignInsFlag)
	}
	return read, nil
}
