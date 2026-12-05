package daemon

// approved_version_news_seed_live_test.go holds the pieces part two's seed
// (approved_version_news_sessions_setup_live_test.go) uses to start its roles through the daemon's
// own start path and to check them: the start of a fixture's roles (startRoles), the rule a claim's
// entries are held to (claimEntries, entryRefusal), the read of a told row, in the seed's
// transaction or in a savepoint of it (heldTold, toldInSavepoint), and the write of a told row by
// hand, checked against the row the start path writes (seedToldRow). Part two's one exchange with
// Dispatch is here too (dispatchExchange), with the identity of the person who approves every
// document (versionNewsPerson) and the Verification document each tree registers
// (versionNewsVerification).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// versionNewsPerson is the person who approves every document, as Dispatch's trusted identity
// header names them: a person's approval is the only one the gate takes (intake's Actor.Person).
const versionNewsPerson = "smoke"

// versionNewsVerification is a Verification document of one check, check, its words words.
func versionNewsVerification(check, words string) string {
	return "# Verification\n\n:::check{#" + check + ` surface="cli" run="go test ./internal/news/"}` + "\n" + words + "\n:::\n"
}

// claimEntries reads the entry role's phases row on issue names and the entry token's claim was
// given, each 0 where its row does not exist: the two numbers whose comparison decides whether a
// holder takes its news directly (record.NewsClaimTakes).
func claimEntries(ctx context.Context, db *store.Pool, issue string, role claim.Role, token claim.Token) (entry, given int64, err error) {
	err = db.QueryRow(ctx, `select coalesce((select entry from phases where issue = $1 and role = $2), 0),
		coalesce((select given_entry from claims where token = $3), 0)`, issue, string(role), string(token)).Scan(&entry, &given)
	return entry, given, err
}

// entryRefusal is why a claim, named name, that stands at entry of its role's phases row and was
// given given does not stand where the daemon's start path leaves every claim it starts: at an
// entry of 1 or more, given that entry. It is "" where the claim stands there. The seed fails a
// run in setup on it, and the sentence names the claim and both numbers.
func entryRefusal(name string, entry, given int64) string {
	if entry >= 1 && given == entry {
		return ""
	}
	return fmt.Sprintf("%s stands at entry %d of its phases row and was given entry %d, where the daemon's start path leaves each claim it starts "+
		"at an entry of 1 or more, given that entry", name, entry, given)
}

// startRoles starts each of roles on issue through the daemon's own start path, in tx, as
// admission's promotion starts them. A tree root's architect is started as the promotion of a
// queued root starts it (workflow.Engine.StartArchitect), on the root recorded at admitted, where
// that promotion finds it: the derivation gives a root at admitted a first task, raised as the
// architect's entry. The root is then recorded again in the phase it stands in, as the transitions
// after that promotion leave it. A child's own architect is started as the child's first phase
// start starts it (workflow.Engine.StartFirstPhase), on the child recorded at admitted, where the
// waiting line finds it once the tree's gate is open: that start queues the child's plain architect
// start, which hands the role no entry and no task, beside the rows of the child's move into
// planning. The child is then recorded again in the phase it stands in. Each is recorded there with
// its task where that phase stands (recordTaskAt). A member's phase worker is
// started as the promotion of a mid-phase member starts it (workflow.Engine.StartPromotedWorker),
// which raises that role's entry on the phase the member stands in, with the phase's resume task
// as the entry's work. Each start queues its role's start on the outbox, and each but the child
// architect's writes its role's phases row. A role that is none of these has no start on that
// path, and is refused. The starts run in one fact (workflow.Engine.OpenFact), settled in tx once
// they are applied (workflow.Engine.SettleFact), as the fact admission's promotion applies is: the
// engine moves, closes or starts a step's run only inside a fact's settle.
func startRoles(ctx context.Context, tx pgx.Tx, records record.Store, engine *workflow.Engine, issue record.Issue, roles []claim.Role) error {
	ctx = engine.OpenFact(ctx)
	for _, role := range roles {
		switch {
		case role == claim.RoleArchitect:
			admitted := issue
			admitted.Phase = phase.Admitted
			if err := records.PutIssue(ctx, tx, admitted); err != nil {
				return err
			}
			if claim.IsTreeRoot(issue.Key, issue.Tree) {
				if err := engine.StartArchitect(ctx, tx, admitted); err != nil {
					return fmt.Errorf("start the architect of %s: %w", issue.Key, err)
				}
			} else if err := engine.StartFirstPhase(ctx, tx, admitted, nil); err != nil {
				return fmt.Errorf("start the first phase of %s, which starts its own architect: %w", issue.Key, err)
			}
			if err := records.PutIssue(ctx, tx, issue); err != nil {
				return err
			}
			if err := recordTaskAt(ctx, tx, records, issue); err != nil {
				return err
			}
		case role == phase.RoleFor(issue.Phase):
			s, err := engine.PromotedScope(ctx, tx, issue, role)
			if err != nil {
				return fmt.Errorf("read the scope the %s of %s starts on: %w", role, issue.Key, err)
			}
			if _, err := engine.StartPromotedWorker(ctx, tx, s, role, false); err != nil {
				return fmt.Errorf("start the %s of %s: %w", role, issue.Key, err)
			}
		default:
			return fmt.Errorf("the fixture names the %s of %s in %s, which the daemon's start path does not start: it starts a root's "+
				"architect, a child's own architect and a member's phase worker", role, issue.Key, issue.Phase)
		}
	}
	return engine.SettleFact(ctx, tx)
}

// versionNewsTold is a row of the told record by the three fields its writers set: versions as the
// database prints them, whether it owes the opening, and its opening's number. versions reads "no
// row" where there is none.
type versionNewsTold struct {
	versions    string
	openingOwed bool
	openingSeq  int64
}

// heldTold is issue's row of the told record for audience ("holder" or "architect") as tx reads
// it.
func heldTold(ctx context.Context, tx pgx.Tx, issue, audience string) (versionNewsTold, error) {
	var told versionNewsTold
	err := tx.QueryRow(ctx, `select versions::text, opening_owed, opening_seq from design_news_told where issue = $1 and audience = $2`,
		issue, audience).Scan(&told.versions, &told.openingOwed, &told.openingSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		return versionNewsTold{versions: "no row"}, nil
	}
	if err != nil {
		return versionNewsTold{}, fmt.Errorf("read the %s row of %s: %w", audience, issue, err)
	}
	return told, nil
}

// toldInSavepoint answers the told row read reads in a savepoint of tx, which is rolled back once
// read has answered, so nothing written to answer it stays. what names the row, for an error. The
// rows a seed writes by hand are checked against the rows the start path writes in such a
// savepoint, for a state the seed itself cannot write.
func toldInSavepoint(ctx context.Context, tx pgx.Tx, what string, read func(pgx.Tx) (versionNewsTold, error)) (versionNewsTold, error) {
	probe, err := tx.Begin(ctx)
	if err != nil {
		return versionNewsTold{}, fmt.Errorf("open the savepoint %s is read in: %w", what, err)
	}
	told, err := read(probe)
	if rollback := probe.Rollback(ctx); rollback != nil && err == nil {
		err = fmt.Errorf("roll back the savepoint %s was read in: %w", what, rollback)
	}
	return told, err
}

// differences is each field of seeded that differs from path, named with both values.
func (seeded versionNewsTold) differences(path versionNewsTold) []string {
	var differs []string
	if seeded.versions != path.versions {
		differs = append(differs, fmt.Sprintf("versions %s as seeded and %s from the start path", seeded.versions, path.versions))
	}
	if seeded.openingOwed != path.openingOwed {
		differs = append(differs, fmt.Sprintf("opening_owed %t as seeded and %t from the start path", seeded.openingOwed, path.openingOwed))
	}
	if seeded.openingSeq != path.openingSeq {
		differs = append(differs, fmt.Sprintf("opening_seq %d as seeded and %d from the start path", seeded.openingSeq, path.openingSeq))
	}
	return differs
}

// seedToldRow writes issue's row of the told record for audience by hand, holding versions and
// owing no opening, and answers how it differs from path, the row the daemon's start path writes
// for the same audience (versionNewsTold.differences), none where it does not. what names the row,
// for an error.
func seedToldRow(ctx context.Context, tx pgx.Tx, issue, audience, versions, what string, path versionNewsTold) ([]string, error) {
	if _, err := tx.Exec(ctx, `insert into design_news_told (issue, audience, versions, opening_owed, told_at)
		values ($1, $2, $3::jsonb, false, now())`, issue, audience, versions); err != nil {
		return nil, fmt.Errorf("seed %s: %w", what, err)
	}
	seeded, err := heldTold(ctx, tx, issue, audience)
	if err != nil {
		return nil, err
	}
	return seeded.differences(path), nil
}

// versionNewsHead is the head of key's pull request.
func versionNewsHead(key string) string { return "head-" + strings.ToLower(key) }

// dispatchExchange sends one request to Dispatch at base through client, identified by identify,
// and answers its status and its body, whatever the status. Its error is a failure before the
// answer, in the words the caller's failure line prints: the encoding of body, the request's own,
// the send ("Dispatch <method> <path>: …") or the read of the answer ("read Dispatch's answer to
// <method> <path>: …"). Part two's requests (sessionsRun.dispatchCall) fail their run on it.
func dispatchExchange(client *http.Client, base, method, path string, body any, identify func(*http.Request)) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, base+path, reader)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	identify(request)
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("Dispatch %s %s: %w", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("read Dispatch's answer to %s %s: %w", method, path, err)
	}
	return response.StatusCode, answer, nil
}

// dispatchUser identifies a request to Dispatch as the person login, through the trusted identity
// header the scratch server takes.
func dispatchUser(login string) func(*http.Request) {
	return func(request *http.Request) { request.Header.Set("X-Dispatch-User", login) }
}

// dispatchRefused is "" where Dispatch answered method path with want, or with any 2xx where want
// is 0, and otherwise the words a FAIL line names that answer in: the request, its status and its
// body.
func dispatchRefused(method, path string, want, status int, answer []byte) string {
	if (want != 0 && status == want) || (want == 0 && status/100 == 2) {
		return ""
	}
	return fmt.Sprintf("Dispatch %s %s = %d %s", method, path, status, answer)
}
