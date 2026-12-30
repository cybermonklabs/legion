package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

const endRestoredRightsCommand = "end-restored-rights"

const endRestoredRightsForm = endRestoredRightsCommand + " <file>"

const endRestoredRightsUsage = "broker: usage: broker " + endRestoredRightsForm +
	", the file with the log lines \"" + api.SignInRevokedMessage + "\" and \"" + api.OperatorActMessage +
	"\" since the backup, one JSON object on each line as the program wrote it, or an empty file where the log has none; of the settings it reads BROKER_DATABASE_URL alone"

var keyThumbprint = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

func runEndRestoredRights(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, endRestoredRightsUsage)
		return 2
	}
	log, err := readLogSinceBackup(args[0])
	if err != nil {
		fmt.Fprintf(stderr, "%s: changed nothing: %v\n", endRestoredRightsCommand, err)
		return 2
	}
	st, database, code := commandStore(ctx, endRestoredRightsCommand, stderr)
	if st == nil {
		return code
	}
	defer st.Close()

	var ended enroll.RestoredRights
	begun, err := bringRestoredTables(ctx, st)
	if err == nil {
		ended, err = endRestoredRights(ctx, st, log)
	}
	done := "changed nothing"
	if begun {
		done = "ended nothing and stored nothing, but may have made tables of this release"
	}
	var serving *enroll.StillServingError
	switch {
	case errors.As(err, &serving):
		fmt.Fprintf(stderr, "%s: %s: %s: %s on it\n", endRestoredRightsCommand, database, done, counted(len(serving.Copies), "broker still counts as serving"))
		for _, c := range serving.Copies {
			fmt.Fprintf(stderr, "  %s, for another %s without a new beat\n", c.Process, c.Counts.Round(time.Millisecond))
		}
		fmt.Fprintf(stderr, "stop each broker on this database, wait for that time and run this again; a backup can hold a beat too, and then waiting is enough\n")
		return 1
	case err != nil:
		fmt.Fprintf(stderr, "%s: %s: %s: %v\n", endRestoredRightsCommand, database, done, err)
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
	log.write(stdout, ended.Ends)
	return 0
}

// bringRestoredTables makes the tables that an older release's backup lacks, and says whether it has begun to. It is
// apart from the end of the rights: a run that stops between the two has ended nothing, and the next one goes on.
func bringRestoredTables(ctx context.Context, st *store.Store) (begun bool, err error) {
	due, err := tablesDue(ctx, st.Pool, st.CheckVersions, false)
	if err != nil || !due {
		return false, err
	}
	if err := enroll.RefuseBesideServing(ctx, st.Pool); err != nil {
		return false, err
	}
	return true, st.Migrate(ctx)
}

func endRestoredRights(ctx context.Context, st *store.Store, log logSinceBackup) (ended enroll.RestoredRights, err error) {
	enrollments, err := enroll.New(&enroll.Service{Store: st}, requests.PendingEnder{})
	if err != nil {
		return enroll.RestoredRights{}, err
	}
	err = pgx.BeginTxFunc(ctx, st.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if ended, err = enrollments.EndRestoredRights(ctx, tx, log.keys, log.ends); err != nil {
			return err
		}
		return requests.RecordWriter{}.ExpireLogins(ctx, tx, time.Date(9999, time.January, 1, 0, 0, 0, 0, time.UTC))
	})
	return ended, err
}

// logSinceBackup is what the file says. Each of its lines is counted in one of the fields, so that an operator can
// compare the counts with the file's own.
type logSinceBackup struct {
	keys       []enroll.RevokedKey
	withoutKey []string
	ends       []serviceends.End
	otherActs  int
	otherLines int
	noJSON     int
	empty      int
}

func readLogSinceBackup(path string) (log logSinceBackup, err error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return logSinceBackup{}, err
	}
	number := 0
	for line := range strings.Lines(string(content)) {
		number++
		if err := log.take(strings.TrimSpace(line)); err != nil {
			return logSinceBackup{}, fmt.Errorf("%s: line %d %w", path, number, err)
		}
	}
	if number != 0 && log.signIns()+log.acts() == 0 {
		return logSinceBackup{}, fmt.Errorf("%s: it has %d lines and none with the message %q or %q; where the log has none since the backup, give an empty file",
			path, number, api.SignInRevokedMessage, api.OperatorActMessage)
	}
	return log, nil
}

func (l *logSinceBackup) signIns() int { return len(l.keys) + len(l.withoutKey) }

func (l *logSinceBackup) acts() int { return len(l.ends) + l.otherActs }

func (l *logSinceBackup) take(line string) error {
	var fields map[string]any
	unread := json.Unmarshal([]byte(line), &fields)
	switch message := fields["message"]; {
	case line == "":
		l.empty++
	case message == api.SignInRevokedMessage:
		return l.takeRevokedSignIn(fields)
	case message == api.OperatorActMessage:
		return l.takeAct(fields)
	case strings.Contains(line, api.SignInRevokedMessage), strings.Contains(line, api.OperatorActMessage):
		if unread != nil {
			return fmt.Errorf("has one of the two messages and is not the program's JSON object: %w", unread)
		}
		return errors.New("has one of the two messages inside another entry: give the program's own line, as it wrote it")
	case !json.Valid([]byte(line)):
		l.noJSON++
	default:
		l.otherLines++
	}
	return nil
}

func (l *logSinceBackup) takeRevokedSignIn(fields map[string]any) error {
	login, _ := fields[api.SignInPersonField].(string)
	person := record.CanonicalLogin(login)
	if person == "" {
		return errors.New("names no person")
	}
	thumbprint, named := fields[api.SignInThumbprintField]
	if !named {
		l.withoutKey = append(l.withoutKey, person)
		return nil
	}
	key, _ := thumbprint.(string)
	if !keyThumbprint.MatchString(key) {
		return fmt.Errorf("has the thumbprint %v, want the 43 characters of one", thumbprint)
	}
	l.keys = append(l.keys, enroll.RevokedKey{Person: person, Thumbprint: key})
	return nil
}

const endOfTheLogReason = "it had ended before the database was restored, by the log"

func (l *logSinceBackup) takeAct(fields map[string]any) error {
	end := serviceends.End{Reason: endOfTheLogReason, By: enroll.RestoredActor}
	var record string
	switch act := fields[api.ActField]; act {
	case api.ActHoldChanged:
		l.otherActs++
		return nil
	case api.ActPodEnded:
		record, _ = fields[api.ActPodField].(string)
		if !api.IsPodUID(record) {
			return fmt.Errorf("has the %s %q, want a pod's uid", api.ActPodField, record)
		}
		end.Kind = serviceends.KindPod
	case api.ActAccountEnded:
		record, _ = fields[api.ActAccountField].(string)
		if err := google.AccountRefusal(api.ActAccountField, record, record); err != nil {
			return fmt.Errorf("ends no account: %w", err)
		}
		end.Kind = serviceends.KindAccount
	default:
		return fmt.Errorf("has the act %v, which this release does not know", act)
	}
	end.Record = record
	at, _ := fields[api.ActAtField].(string)
	var err error
	if end.At, err = time.Parse(time.RFC3339Nano, at); err != nil || end.At.IsZero() {
		return fmt.Errorf("has the time %s %q, want one like %s", api.ActAtField, at, time.RFC3339)
	}
	// A line that somebody wrote by hand, for an end that got no answer, names nobody.
	if by, named := fields[api.ActByField]; named {
		operator, _ := by.(string)
		if operator == "" {
			return fmt.Errorf("has the operator %v, want an account", by)
		}
		end.By = operator
	}
	l.ends = append(l.ends, end)
	return nil
}

// write prints the counts of the file's lines, and each end of stored, which are those that changed the database.
func (l *logSinceBackup) write(w io.Writer, stored []serviceends.End) {
	fmt.Fprintf(w, "lines of the file: %d\n", l.signIns()+l.acts()+l.otherLines+l.noJSON+l.empty)
	fmt.Fprintf(w, "lines %q: %d\n", api.SignInRevokedMessage, l.signIns())
	fmt.Fprintf(w, "  with the key of the sign-in: %d\n", len(l.keys))
	fmt.Fprintf(w, "  without a thumbprint: %d\n", len(l.withoutKey))
	for _, person := range l.withoutKey {
		fmt.Fprintf(w, "    %s\n", person)
	}
	fmt.Fprintf(w, "lines %q: %d\n", api.OperatorActMessage, l.acts())
	fmt.Fprintf(w, "  ends stored: %d\n", len(stored))
	for _, end := range stored {
		what := "pod"
		if end.Kind == serviceends.KindAccount {
			what = "account"
		}
		fmt.Fprintf(w, "    the %s %s at %s\n", what, end.Record, end.At.UTC().Format(time.RFC3339Nano))
	}
	fmt.Fprintf(w, "  ends that another line gave or the database had: %d\n", len(l.ends)-len(stored))
	fmt.Fprintf(w, "  acts that end nothing: %d\n", l.otherActs)
	fmt.Fprintf(w, "other lines: %d\n", l.otherLines)
	fmt.Fprintf(w, "lines that are no JSON: %d\n", l.noJSON)
	fmt.Fprintf(w, "empty lines: %d\n", l.empty)
}
