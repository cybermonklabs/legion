//go:build testhooks

package apitest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	CapabilityChecksPath        = "/api/v2/me/capability-checks"
	CapabilityActingSession     = "ses_capability_actor"
	CapabilityControllerSession = "ses_capability_controller"
	CapabilityTitled            = BrokerTestProject + "-1"
	CapabilityOwnP0             = BrokerTestProject + "-2"
	CapabilityPriorityTwo       = BrokerTestProject + "-3"
	CapabilityControlled        = BrokerTestProject + "-4"
	CapabilityKeyedPriority     = BrokerTestProject + "-5"
	CapabilityPrivateIssue      = PrivateTestProject + "-1"
	CapabilityCommentPrefix     = "cafe0001"
	CapabilityPrivateComment    = "c0ffee00-0000-4000-8000-000000000001"
)

type CapabilityWire struct {
	Mu       sync.Mutex
	Database *store.Store
	Sent     *storetest.SentStatements
}

type CredentialClass struct {
	Name    string
	Session string
	Acting  bool
	Request func(t *testing.T, method, path string, body any) *http.Request
}

func (class CredentialClass) Actor() any {
	if !class.Acting {
		return nil
	}
	return map[string]any{"kind": "session", "id": CapabilityActingSession}
}

func CredentialClassNamed(t *testing.T, classes []CredentialClass, name string) CredentialClass {
	t.Helper()
	for _, class := range classes {
		if class.Name == name {
			return class
		}
	}
	t.Fatalf("no credential class %s", name)
	return CredentialClass{}
}

const AbsentRowsStatement = `select coalesce(array_agg(named.id), '{}') from unnest($1::text[]) as named (id)
	where not exists (select from issues where key = named.id)
		and not exists (select from projects where key = named.id)
		and not exists (select from artifacts where id::text = named.id)
		and not exists (select from asks where id::text = named.id)
		and not exists (select from comments where id::text = named.id)
		and not exists (select from messages where id::text = named.id)
		and not exists (select from check_results where id::text = named.id)
		and not exists (select from graph_nodes where id = named.id)`

type CapabilityAnswerForTest struct {
	Command  string                  `json:"command"`
	Decision string                  `json:"decision"`
	Steps    []CapabilityStepForTest `json:"steps"`
	Gaps     []CapabilityGapForTest  `json:"gaps"`
}

type CapabilityStepForTest struct {
	Method  string `json:"method"`
	Route   string `json:"route"`
	Path    string `json:"path"`
	Verdict string `json:"verdict"`
	Code    string `json:"code"`
	Reason  string `json:"reason"`
	Input   string `json:"input"`
	Message string `json:"message"`
}

type CapabilityGapForTest struct {
	Reason  string `json:"reason"`
	Input   string `json:"input"`
	Message string `json:"message"`
}

type Checked struct {
	Response *httptest.ResponseRecorder
	Answer   CapabilityAnswerForTest
}

func CapabilityRequest(class CredentialClass, command string, targets map[string]string, policy map[string]any) map[string]any {
	named := map[string]any{}
	for name, value := range policy {
		named[name] = value
	}
	if _, chosen := named["actor"]; !chosen {
		if actor := class.Actor(); actor != nil {
			named["actor"] = actor
		}
	}
	return map[string]any{"command": command, "targets": targets, "policy": named}
}

type CallResult struct {
	Status       int
	Code         string
	Body         string
	Method, Path string
}

func OneStep(t *testing.T, what string, answer CapabilityAnswerForTest) CapabilityStepForTest {
	t.Helper()
	if len(answer.Steps) != 1 {
		t.Fatalf("%s: %d steps, want one: %+v", what, len(answer.Steps), answer)
	}
	return answer.Steps[0]
}

func RequireCapabilityReadTrace(t *testing.T, command string, statements []RequestTraceStatement) {
	t.Helper()
	if command == "dispatch_result" {
		for i, statement := range statements {
			if statement.Sql == cievents.ReceiptReadStartSQL && i > 0 &&
				NormalizedStatement(statements[i-1].Sql) == "rollback" {
				RequireCapabilityReadOnlyTransaction(t, command, statements[:i])
				RequireCapabilityReadOnlyTransaction(t, command, statements[i:])
				return
			}
		}
	}
	RequireCapabilityReadOnlyTransaction(t, command, statements)
}

func RequireCapabilityReadOnlyTransaction(t *testing.T, command string, statements []RequestTraceStatement) {
	t.Helper()
	faults := capabilityTransactionFaults(command, statements)
	for _, fault := range faults {
		t.Error(fault)
	}
	if len(faults) != 0 {
		t.Logf("the check's statements: %+v", statements)
	}
	if CheckBegins(statements) < 0 {
		t.FailNow()
	}
}

// CapabilityTransactionFaults says what is wrong with the statements of a capability check. Each
// statement must be part of finding out who the caller is, or a read of the check's one read-only
// transaction, and that transaction must begin, read what the caller sees, and end.
func CapabilityTransactionFaults(statements []RequestTraceStatement) []string {
	return capabilityTransactionFaults("", statements)
}

func capabilityTransactionFaults(command string, statements []RequestTraceStatement) (faults []string) {
	fault := func(format string, arguments ...any) { faults = append(faults, fmt.Sprintf(format, arguments...)) }
	begun := CheckBegins(statements)
	if begun < 0 {
		fault("the check began no transaction")
		return faults
	}
	begin := statements[begun]
	if NormalizedStatement(begin.Sql) != "begin isolation level repeatable read read only" || begin.Before != 'I' || begin.After != 'T' {
		fault("the check began %q (transaction status %c -> %c), want an idle connection opening a healthy repeatable read, read only transaction", begin.Sql, begin.Before, begin.After)
	}
	for _, statement := range statements {
		if !statement.Traced && !statement.LiftedPrepare {
			fault("the check's wire executed SQL with no attributable status observation on connection %d: %q", statement.Connection, statement.Sql)
		}
		if statement.Failed {
			fault("the check's wire statement failed with SQLSTATE %s: %q", statement.Code, statement.Sql)
		}
		escaped, err := capabilitySQLHasUnicodeIdentifier(statement.Sql)
		if err != nil {
			fault("the check's wire SQL could not be scanned (transaction status %c -> %c): %q: %v", statement.Before, statement.After, statement.Sql, err)
		} else if escaped {
			fault("the check's wire SQL uses an undecoded Unicode-escaped identifier (transaction status %c -> %c): %q", statement.Before, statement.After, statement.Sql)
		}
	}
	for _, statement := range CapabilityUnexpectedPrelude(command, statements[:begun]) {
		fault("before its transaction the check ran %q (connection %d, transaction status %c -> %c), which is no statement bound to the actual caller's credential rows",
			statement.Sql, statement.Connection, statement.Before, statement.After)
	}
	ended, visible := false, false
	for _, statement := range statements[begun+1:] {
		lower := NormalizedStatement(pgmigrate.WithoutComments(statement.Sql))
		if statement.Connection != begin.Connection {
			fault("the check ran %q on connection %d, outside its transaction on connection %d", statement.Sql, statement.Connection, begin.Connection)
		}
		if NormalizedStatement(statement.Sql) == NormalizedStatement(access.VisibleProjectsSQL) && !ended &&
			statement.Connection == begin.Connection && statement.Before == 'T' && statement.After == 'T' && statement.Traced && !statement.Failed {
			visible = true
		}
		switch {
		case ended:
			fault("after its transaction the check ran %q (transaction status %c -> %c)", statement.Sql, statement.Before, statement.After)
		case lower == "rollback" || lower == "commit":
			if statement.Before != 'T' || statement.After != 'I' {
				fault("the check ended its transaction with %q (transaction status %c -> %c), want a healthy transaction becoming idle", statement.Sql, statement.Before, statement.After)
			}
			ended = true
		case capabilityTransactionStatement.MatchString(lower):
			fault("the check changed its transaction: %q", statement.Sql)
		case capabilityLockStatement.MatchString(lower):
			fault("the check took a lock: %q", statement.Sql)
		case !capabilityStatementHasNoWrites(statement.Sql) || writeStatement.MatchString(lower):
			fault("the check wrote: %q", statement.Sql)
		case !capabilityReadStatement.MatchString(lower) || capabilityEffectStatement.MatchString(lower) || len(pgmigrate.Statements(statement.Sql)) != 1:
			fault("the check ran SQL that is not one side-effect-free read: %q", statement.Sql)
		}
		if lower != "rollback" && lower != "commit" && (statement.Before != 'T' || statement.After != 'T') {
			fault("the check ran %q outside a healthy transaction (transaction status %c -> %c)", statement.Sql, statement.Before, statement.After)
		}
	}
	if !visible {
		fault("the check recorded no healthy caller visibility read inside its transaction")
	}
	if !ended {
		fault("the check ended no transaction")
	}
	return faults
}

// CapabilityUnexpectedPrelude returns statements the capability may not run before its snapshot.
func CapabilityUnexpectedPrelude(command string, statements []RequestTraceStatement) []RequestTraceStatement {
	var unexpected []RequestTraceStatement
	receiptClockRead := false
	for _, statement := range statements {
		idle := statement.Before == 'I' && statement.After == 'I'
		if command == "dispatch_result" && idle {
			switch statement.Sql {
			case cievents.ReceiptReadStartSQL:
				if !receiptClockRead {
					receiptClockRead = true
					continue
				}
			case cievents.ReceiptFetchOutcomeSQL:
				if receiptClockRead {
					continue
				}
			}
		}
		if !statement.CallerResolution || !statement.CallerTransaction && !idle {
			unexpected = append(unexpected, statement)
		}
	}
	return unexpected
}
