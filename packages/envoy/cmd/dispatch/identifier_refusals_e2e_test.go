//go:build e2e

package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	idRefModeEnv               = "IDENTIFIER_REFUSALS_E2E_MODE"
	idRefDispatchBinEnv        = "IDENTIFIER_REFUSALS_E2E_DISPATCH_BIN"
	idRefDispatchCommitEnv     = "IDENTIFIER_REFUSALS_E2E_DISPATCH_COMMIT"
	idRefDispatchCLIEnv        = "IDENTIFIER_REFUSALS_E2E_DISPATCH_CLI"
	idRefBaseBinEnv            = "IDENTIFIER_REFUSALS_E2E_BASE_BIN"
	idRefBaseCommitEnv         = "IDENTIFIER_REFUSALS_E2E_BASE_COMMIT"
	idRefBaseCLIEnv            = "IDENTIFIER_REFUSALS_E2E_BASE_CLI"
	idRefWarningBinEnv         = "IDENTIFIER_REFUSALS_E2E_WARNING_BIN"
	idRefWarningCommitEnv      = "IDENTIFIER_REFUSALS_E2E_WARNING_COMMIT"
	idRefWarningCLIEnv         = "IDENTIFIER_REFUSALS_E2E_WARNING_CLI"
	idRefListenerBinEnv        = "IDENTIFIER_REFUSALS_E2E_LISTENER_BIN"
	idRefBaseListenerBinEnv    = "IDENTIFIER_REFUSALS_E2E_BASE_LISTENER_BIN"
	idRefWarningListenerBinEnv = "IDENTIFIER_REFUSALS_E2E_WARNING_LISTENER_BIN"
	idRefWAPIHostBinEnv        = "IDENTIFIER_REFUSALS_E2E_W_APIHOST_BIN"
	idRefBAPIHostBinEnv        = "IDENTIFIER_REFUSALS_E2E_B_APIHOST_BIN"
	idRefHAPIHostBinEnv        = "IDENTIFIER_REFUSALS_E2E_H_APIHOST_BIN"
	idRefPreStageSeedBinEnv    = "IDENTIFIER_REFUSALS_E2E_PRESTAGE_SEED_BIN"
	idRefPreStageSeedCommitEnv = "IDENTIFIER_REFUSALS_E2E_PRESTAGE_SEED_COMMIT"
	idRefHeadTreeEnv           = "IDENTIFIER_REFUSALS_E2E_HEAD_TREE"
	idRefBaseTreeEnv           = "IDENTIFIER_REFUSALS_E2E_BASE_TREE"
	idRefWarningTreeEnv        = "IDENTIFIER_REFUSALS_E2E_WARNING_TREE"
	idRefPreStageSeedTreeEnv   = "IDENTIFIER_REFUSALS_E2E_PRESTAGE_SEED_TREE"
	idRefIssuerBinEnv          = "IDENTIFIER_REFUSALS_E2E_ISSUER_BIN"
	idRefEvidenceDirEnv        = "IDENTIFIER_REFUSALS_E2E_EVIDENCE_DIR"
	idRefManifestEnv           = "IDENTIFIER_REFUSALS_E2E_MANIFEST"
	idRefDevSelectorEnv        = "IDENTIFIER_REFUSALS_E2E_DEV_SELECTOR"
	idRefShardEnv              = "IDENTIFIER_REFUSALS_E2E_SHARD"
)

const (
	idRefHistoricalBaseSeedBinEnv         = "IDENTIFIER_REFUSALS_E2E_HISTORICAL_BASE_SEED_BIN"
	idRefHistoricalBaseSeedCommitEnv      = "IDENTIFIER_REFUSALS_E2E_HISTORICAL_BASE_SEED_COMMIT"
	idRefHistoricalBaseSeedTreeEnv        = "IDENTIFIER_REFUSALS_E2E_HISTORICAL_BASE_SEED_TREE"
	idRefHistoricalBaseSeedCLIEnv         = "IDENTIFIER_REFUSALS_E2E_HISTORICAL_BASE_SEED_CLI"
	idRefHistoricalBaseSeedListenerBinEnv = "IDENTIFIER_REFUSALS_E2E_HISTORICAL_BASE_SEED_LISTENER_BIN"
	idRefHistoricalWarningSeedBinEnv      = "IDENTIFIER_REFUSALS_E2E_HISTORICAL_WARNING_SEED_BIN"
	idRefHistoricalWarningSeedCommitEnv   = "IDENTIFIER_REFUSALS_E2E_HISTORICAL_WARNING_SEED_COMMIT"
	idRefHistoricalWarningSeedTreeEnv     = "IDENTIFIER_REFUSALS_E2E_HISTORICAL_WARNING_SEED_TREE"
	idRefHistoricalWarningSeedCLIEnv      = "IDENTIFIER_REFUSALS_E2E_HISTORICAL_WARNING_SEED_CLI"
	idRefHistoricalWarningSeedListenerEnv = "IDENTIFIER_REFUSALS_E2E_HISTORICAL_WARNING_SEED_LISTENER_BIN"
)

const (
	idRefModeComplete    = "complete"
	idRefModeWarningOnly = "warning-only"
	idRefModeProduction  = "production"
	idRefModeRehearsal   = "rehearsal"

	idRefCanonicalOrigin      = "https://a.example.test"
	idRefCanonicalHost        = "a.example.test"
	idRefPersonEmail          = "ada@example.test"
	idRefPersonGroup          = "identifier-refusals-e2e-people"
	idRefListenerAudience     = "envoy-listener-e2e"
	idRefDispatchPrincipal    = "system:serviceaccount:e2e:dispatch"
	idRefListenerAPIToken     = "identifier-refusals-listener-api-token"
	idRefSharedAgentSess      = "0195d1a0-3242-7000-8000-00000000e2e1"
	idRefBrokerSession        = "0195d1a0-3242-7000-8000-00000000e2e2"
	idRefProjectKey           = "IDRF"
	idRefGitHubOwner          = "acme"
	idRefGitHubRepo           = "widgets"
	idRefGitHubFullRepo       = "acme/widgets"
	idRefGitHubBranch         = "main"
	idRefGitHubCommit         = "1111111111111111111111111111111111111111"
	idRefGitHubRollbackCommit = "2222222222222222222222222222222222222222"
	idRefGitHubAppClientID    = "Iv1.idrefe2e"
	idRefBlobBucket           = "idref-blobs"
	idRefS3Secret             = "test"
)

var idRefFullCommitRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

func loadIdentifierInventory(t *testing.T) identifierInventoryFile {
	t.Helper()
	inv, _ := readIdentifierInventory(t)
	return inv
}

// readIdentifierInventory is loadIdentifierInventory with the SHA-256 of the bytes it decoded,
// which a run's shard record carries so the union can require one inventory of every shard.
func readIdentifierInventory(t *testing.T) (identifierInventoryFile, string) {
	t.Helper()
	path := filepath.Join("..", "..", "internal", "dispatch", "api", "testdata", "identifier-inventory.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read identifier inventory %s: %v", path, err)
	}
	var inv identifierInventoryFile
	if err := json.Unmarshal(data, &inv); err != nil {
		t.Fatalf("decode identifier inventory %s: %v", path, err)
	}
	if len(inv.Entries) == 0 {
		t.Fatalf("identifier inventory %s holds no entries", path)
	}
	sum := sha256.Sum256(data)
	return inv, hex.EncodeToString(sum[:])
}

// Entry builders and subtest families are registered from the other
// identifier_refusals_*_e2e_test.go files through init(), so one file per inventory row or family
// owns its requests.

type identifierEntryKey struct {
	Method  string
	Pattern string
	Field   string
	Branch  string
}

func (e identifierInventoryEntry) key() identifierEntryKey {
	return identifierEntryKey{
		Method:  e.Method,
		Pattern: e.Pattern,
		Field:   e.Field,
		Branch:  e.Branch,
	}
}

type identifierBuiltRequest struct {
	Method                 string
	Path                   string
	Body                   string
	Headers                http.Header
	Credential             identifierCredentialKind
	UserAgent              string
	IdempotencyKey         string
	SideTokens             []identifierSideTokenPair
	StructuredExceptions   []identifierStructuredException
	ExtraTables            []string
	ExpectWarning          bool
	ExpectedWarningRoute   string
	ExpectedWarningField   string
	IDPaths                map[string]string
	TimestampPaths         map[string]identifierTimestampBinding
	HeadVolatileTimestamps []string
	R4Permissions          []identifierR4Permission
	DeriveETag             func(left, right identifierObservedAnswer) (wantLeft, wantRight, source string)
	// RecipientSeeds is what the builder's seeds give B's recipient selection for this request: the
	// events B's answer names and each stored value the selection reads (identifierRecipientSeeds),
	// from which refusal-build predicts WB-1's value for a route whose class has items. Nil where
	// the builder fills none.
	RecipientSeeds *identifierRecipientSeeds
	// RewriteRun is, on a request that starts an ask's rewrite, the run the case's model stand-in
	// scripts, which refusal-build gives WB-52's ask_rewrites rule (identifierWToBFixture.RewriteRun).
	RewriteRun        *identifierWToBRewriteRun
	AfterWarningWrite func(t *testing.T, stack *identifierRoleStack, ans httpAnswer)
	// AfterBaseWrite runs on B's answer to a control or answered-by form in refusal-build, as
	// AfterWarningWrite runs on W's answer in warning-build.
	AfterBaseWrite func(t *testing.T, stack *identifierRoleStack, ans httpAnswer)
	// AfterComparison binds the generated values of one comparison's two answers to each side's own
	// rows. It runs on B and H, and under a soft handle (identifierRunSoftly) on W and B, and on W
	// and H where AfterWToHComparison is nil, so a check that fails leaves values unbound rather than
	// failing the case.
	AfterComparison     func(t testing.TB, req *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder)
	AfterWToHComparison func(t *testing.T, req *identifierBuiltRequest, wStack, hStack *identifierRoleStack, wAns, hAns identifierObservedAnswer, binder *identifierIDBinder)
	// Renew registers again, on the stack that serves the request, a session of the case's own that
	// the request acts as, once the stack has renewed its fixture sessions and before the request's
	// window opens (sendBuiltWitnessed), so that session reads live at the request on every build. A
	// caller that opens a window of its own before the send gives none: it would write inside it.
	Renew func(t *testing.T)
	// ExchangeHook reads a source of the case's answer on the stack that serves each request of the
	// case, at that request (identifierExchangeHook).
	ExchangeHook identifierExchangeHook
	// ReadTables are tables whose rows the request's capture reads for the W-to-B list's builders
	// (identifierRequestEffectDelta.AfterRows) without adding them to its compared set: one the set
	// names anyway is compared as the set's, and no comparison sees any other, which the table guard
	// holds unchanged across the window by its fingerprint, as every table outside the set.
	ReadTables []string
	// WindowBound is the span bound the case names for the window of the request's capture, where
	// it needs longer than identifierWindowSpanBound (identifierWindowSpan); zero names none.
	WindowBound      time.Duration
	inventoryEffects *identifierRequestEffectDelta
	// FreshBrokerToken, where set, is the broker token a credBrokerPerson request presents in place
	// of the rig's (identifierSharedRig.freshBrokerPersonToken): one no Dispatch process answered
	// before the request's window, so its capture waits out no earlier introspection, and the
	// window must hold the introspection of this token or the case fails (identifierFreshBrokerAnswer).
	FreshBrokerToken string
	// UnprotectedLoneCR is why a lone-CR value the request sends in an identifier carries no side
	// token, with where its family proves that reason; the shared send path's check then leaves the
	// request out (identifierSharedRig.noteLoneCRSend).
	UnprotectedLoneCR string
	// priorState, where set, receives the before snapshot of the request's inventory capture where
	// the capture read one, which mixed-build holds to the other database's (famMiscPriorStateDiffs).
	priorState *identifierEffectSnapshot
	// writerTerms, where set, receives the mark of the related checks deferred on the request's
	// database, read while the request's capture holds the sweep, for the writer window that closes
	// after it (famMiscWriterLog.recordClosed).
	writerTerms *identifierWriterTerms
	// SettleIdentity, on a request whose statement count a comparison binds exactly, settles the
	// identity reads its credential costs (identifierIdentityRead): where the identity cache keeps
	// that credential, the send first waits out the cache's bound since the stack's last request
	// presenting it, and reads a personal token's last use before and after the exchange.
	SettleIdentity bool
}

// identifierExchangeMoment is when sendBuiltWitnessed calls a request's exchange hook.
type identifierExchangeMoment string

const (
	// identifierBeforeExchange is just before the request is written.
	identifierBeforeExchange identifierExchangeMoment = "before"
	// identifierAfterExchange is right after the request's whole answer is read.
	identifierAfterExchange identifierExchangeMoment = "after"
)

// identifierExchangePoint is one call of a request's exchange hook: the stack that serves the
// request, the method it is sent with (GET for a HEAD's paired GET) and the moment.
type identifierExchangePoint struct {
	Stack  *identifierRoleStack
	Method string
	Moment identifierExchangeMoment
}

// identifierExchangeHook reads, on the stack that serves a request, a source the case binds a
// value of the answer to, at the request itself: a read when the comparison runs finds what the
// stack's later requests wrote there (a pin, a singleton's updated_at, a token's last_used_at).
// sendBuiltWitnessed calls Read on that stack before and after every request it sends, warning-build's
// W, refusal-build's B and H and each HEAD's paired GET, and keeps what it answers on that stack
// under Key (identifierRoleStack.exchangeReads), where the case's binder reads each side's from its
// own stack in AfterComparison. A Read only reads: it runs inside the request's capture window.
type identifierExchangeHook struct {
	// Key names the case's reads on each stack. Every build of a case shares it (the case's Seq),
	// so the W-to-B binder, which runs with B's request, finds W's reads under it on W's stack.
	Key  string
	Read func(ctx context.Context, at identifierExchangePoint) (any, error)
}

// identifierExchangeRead is what one call of a request's exchange hook answered.
type identifierExchangeRead struct {
	Method string
	Moment identifierExchangeMoment
	Value  any
	Err    error
}

// identifierExchangeReads is each read one key's exchange hook made on one stack, in the order made.
type identifierExchangeReads []identifierExchangeRead

// value is what the last read at moment of an exchange sent with method answered, and whether it
// answered one: a binder that finds none leaves its value unbound. A binder that binds a HEAD's
// paired GET reads method GET.
func (r identifierExchangeReads) value(method string, moment identifierExchangeMoment) (any, bool) {
	for i := len(r) - 1; i >= 0; i-- {
		if read := r[i]; strings.EqualFold(read.Method, method) && read.Moment == moment {
			return read.Value, read.Err == nil
		}
	}
	return nil, false
}

type identifierCaseEnv struct {
	Stack   *identifierRoleStack
	Project string
	Form    string
	Seq     int64
}

type identifierEntryBuilder func(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest

type registeredEntryBuilder struct {
	ID      string
	Key     identifierEntryKey
	Forms   []string
	Builder identifierEntryBuilder
}

type identifierFamilyHook struct {
	Name            string
	Modes           []string
	Implemented     bool
	NeedsUpgradedDB bool
	Run             func(t *testing.T, h *identifierRefusalsHarness)
}

type identifierWarningSeedHook struct {
	Name string
	// App is whether a request of the seeder reaches a route that reads GitHub through the GitHub
	// App: the legacy seeding runs it on a W process with the App, inside that process's
	// rate-reading window, and every other seeder on a W process without it, as B and H read the
	// migrated database (seedWarningOnce).
	App  bool
	Seed func(t *testing.T, w *identifierRoleStack)
}

type identifierStackEnvContributor func(t *testing.T, role string, env map[string]string)

type identifierStackOptions struct {
	DatabaseURL string
	GitHub      bool
	DisableNATS bool
	// inventoryPhase names the boot in the difference inventory when it is not a fresh start
	// (a newer build migrating an older build's database).
	inventoryPhase string
}

var (
	idRefRegistryMu       sync.Mutex
	idRefEntryBuilders    map[string]registeredEntryBuilder
	idRefEntryBuildersByK map[identifierEntryKey]string
	idRefFamilyOrder      []string
	idRefFamilies         map[string]identifierFamilyHook
	idRefWarningSeedHooks []identifierWarningSeedHook
	idRefStackEnvHooks    []identifierStackEnvContributor
	idRefGitHubEntries    map[string]bool
	idRefOwnStackEntries  map[string]bool
)

func registerIdentifierEntryBuilder(id string, key identifierEntryKey, forms []string, builder identifierEntryBuilder) {
	idRefRegistryMu.Lock()
	defer idRefRegistryMu.Unlock()
	if id == "" || builder == nil {
		panic("registerIdentifierEntryBuilder requires non-empty id and non-nil builder")
	}
	if idRefEntryBuilders == nil {
		idRefEntryBuilders = map[string]registeredEntryBuilder{}
	}
	if idRefEntryBuildersByK == nil {
		idRefEntryBuildersByK = map[identifierEntryKey]string{}
	}
	if _, dup := idRefEntryBuilders[id]; dup {
		panic("duplicate identifier entry builder id: " + id)
	}
	if prev, dup := idRefEntryBuildersByK[key]; dup {
		panic(fmt.Sprintf("duplicate identifier entry builder key %+v: %s and %s", key, prev, id))
	}
	if len(forms) == 0 {
		panic(fmt.Sprintf("registerIdentifierEntryBuilder(%s): must register at least one inventory form name", id))
	}
	seen := map[string]bool{}
	for _, f := range forms {
		if !isKnownIdentifierForm(f) {
			panic(fmt.Sprintf("registerIdentifierEntryBuilder(%s): unknown form %q (allowed vocabulary: %v)", id, f, knownIdentifierForms))
		}
		if seen[f] {
			panic(fmt.Sprintf("registerIdentifierEntryBuilder(%s): duplicate form %q", id, f))
		}
		seen[f] = true
	}
	idRefEntryBuilders[id] = registeredEntryBuilder{
		ID:      id,
		Key:     key,
		Forms:   slices.Clone(forms),
		Builder: builder,
	}
	idRefEntryBuildersByK[key] = id
}

func registerIdentifierGitHubEntries(ids ...string) {
	idRefRegistryMu.Lock()
	defer idRefRegistryMu.Unlock()
	if idRefGitHubEntries == nil {
		idRefGitHubEntries = map[string]bool{}
	}
	for _, id := range ids {
		if id == "" {
			panic("registerIdentifierGitHubEntries requires non-empty entry IDs")
		}
		idRefGitHubEntries[id] = true
	}
}

// registerIdentifierOwnStackEntries names entries whose warning-build and refusal-build run on
// stacks of their own, without the GitHub App (startEntryStack): an entry whose accepted forms leave
// state a later entry's request reads on every stack it runs on, so the state ends with its stacks.
func registerIdentifierOwnStackEntries(ids ...string) {
	idRefRegistryMu.Lock()
	defer idRefRegistryMu.Unlock()
	if idRefOwnStackEntries == nil {
		idRefOwnStackEntries = map[string]bool{}
	}
	for _, id := range ids {
		if id == "" {
			panic("registerIdentifierOwnStackEntries requires non-empty entry IDs")
		}
		idRefOwnStackEntries[id] = true
	}
}

func registerIdentifierFamily(hook identifierFamilyHook) {
	idRefRegistryMu.Lock()
	defer idRefRegistryMu.Unlock()
	if idRefFamilies == nil {
		idRefFamilies = map[string]identifierFamilyHook{}
	}
	idRefFamilyOrder = registerIdentifierByName(idRefFamilies, idRefFamilyOrder, hook.Name, hook,
		func(h identifierFamilyHook) bool { return h.Implemented })
}

func registerIdentifierWarningSeeder(hook identifierWarningSeedHook) {
	idRefRegistryMu.Lock()
	defer idRefRegistryMu.Unlock()
	if hook.Seed == nil {
		panic("registerIdentifierWarningSeeder requires a non-nil seed")
	}
	idRefWarningSeedHooks = append(idRefWarningSeedHooks, hook)
}

func registerIdentifierStackEnv(fn identifierStackEnvContributor) {
	idRefRegistryMu.Lock()
	defer idRefRegistryMu.Unlock()
	if fn == nil {
		panic("registerIdentifierStackEnv requires a non-nil contributor")
	}
	idRefStackEnvHooks = append(idRefStackEnvHooks, fn)
}

func init() {
	// Every family the check requires starts unimplemented, so inventory/every-entry-ran names
	// a family whose file is missing instead of the run passing without it.
	allModes := []string{idRefModeComplete, idRefModeProduction}
	completeOnly := []string{idRefModeComplete}
	for _, spec := range []struct {
		name  string
		modes []string
	}{
		{"legacy", allModes},
		{"whole-set", allModes},
		{"reads", allModes},
		{"upload-clients", allModes},
		{"keyed", allModes},
		{"keyed/legacy-refusal-replay", allModes},
		{"keyed/w-created-replays", completeOnly},
		{"structured-member", allModes},
		{"stored-identifier", allModes},
		{"client", allModes},
		{"mixed-build", completeOnly},
		{"free-text", allModes},
		{"logs", allModes},
		{"main-control", completeOnly},
		{"main-control-r01-post-v1", completeOnly},
		{"main-control-r01-delete-put", completeOnly},
		{"main-control-r02-delete", completeOnly},
		{"main-control-r02-get-head", completeOnly},
		{"main-control-r02-patch", completeOnly},
		{"main-control-r02-post-v1", completeOnly},
		{"main-control-r02-post-put-v2", completeOnly},
		{"main-control-r02-put-v1", completeOnly},
		{"main-control-r03-on", completeOnly},
		{"r4", allModes},
	} {
		registerIdentifierFamily(identifierFamilyHook{
			Name:        spec.name,
			Modes:       spec.modes,
			Implemented: false,
		})
	}
}

type identifierCoverageTracker struct {
	mu                   sync.Mutex
	warningRan           map[string]map[string]bool
	warningNotApplicable map[string]map[string]bool
	refusalRan           map[string]map[string]bool
	familiesRan          map[string]bool
	readsRan             map[string]bool
	mixedRan             map[string]bool
	r4Ran                map[string]bool
}

func newIdentifierCoverageTracker() *identifierCoverageTracker {
	return &identifierCoverageTracker{
		warningRan:           map[string]map[string]bool{},
		warningNotApplicable: map[string]map[string]bool{},
		refusalRan:           map[string]map[string]bool{},
		familiesRan:          map[string]bool{},
		readsRan:             map[string]bool{},
		mixedRan:             map[string]bool{},
		r4Ran:                map[string]bool{},
	}
}

func (c *identifierCoverageTracker) recordWarning(id, form string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.warningRan[id] == nil {
		c.warningRan[id] = map[string]bool{}
	}
	c.warningRan[id][form] = true
}

func (c *identifierCoverageTracker) recordWarningNotApplicable(id, form string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.warningNotApplicable[id] == nil {
		c.warningNotApplicable[id] = map[string]bool{}
	}
	c.warningNotApplicable[id][form] = true
}
func (c *identifierCoverageTracker) recordRefusal(id, form string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refusalRan[id] == nil {
		c.refusalRan[id] = map[string]bool{}
	}
	c.refusalRan[id][form] = true
}

func (c *identifierCoverageTracker) recordFamily(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.familiesRan[name] = true
}

func (c *identifierCoverageTracker) recordRead(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readsRan[id] = true
}

func (c *identifierCoverageTracker) recordMixed(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mixedRan[id] = true
}

func (c *identifierCoverageTracker) recordR4Case(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.r4Ran[name] = true
}

func (c *identifierCoverageTracker) ran(u identifierShardUnit) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch u.Kind {
	case identifierUnitEntry:
		switch u.Phase {
		case identifierPhaseWarning:
			return c.warningRan[u.Name][u.Form]
		case identifierPhaseNotApplicable:
			return c.warningNotApplicable[u.Name][u.Form]
		case identifierPhaseRefusal:
			return c.refusalRan[u.Name][u.Form]
		}
	case identifierUnitFamily:
		return c.familiesRan[u.Name]
	case identifierUnitRead:
		return c.readsRan[u.Name]
	case identifierUnitMixed:
		return c.mixedRan[u.Name]
	case identifierUnitR4:
		return c.r4Ran[u.Name]
	}
	return false
}

// units lists every unit the run ran, sorted. The r4 family is listed by its cases.
func (c *identifierCoverageTracker) units() []identifierShardUnit {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []identifierShardUnit
	for phase, ran := range map[string]map[string]map[string]bool{
		identifierPhaseWarning:       c.warningRan,
		identifierPhaseNotApplicable: c.warningNotApplicable,
		identifierPhaseRefusal:       c.refusalRan,
	} {
		for id, forms := range ran {
			for form, ok := range forms {
				if ok {
					out = append(out, identifierShardUnit{Kind: identifierUnitEntry, Phase: phase, Name: id, Form: form})
				}
			}
		}
	}
	for name := range c.familiesRan {
		if name != identifierR4Family {
			out = append(out, identifierShardUnit{Kind: identifierUnitFamily, Name: name})
		}
	}
	for id := range c.readsRan {
		out = append(out, identifierShardUnit{Kind: identifierUnitRead, Name: id})
	}
	for id := range c.mixedRan {
		out = append(out, identifierShardUnit{Kind: identifierUnitMixed, Name: id})
	}
	for name := range c.r4Ran {
		out = append(out, identifierShardUnit{Kind: identifierUnitR4, Name: name})
	}
	sortIdentifierShardUnits(out)
	return out
}

type identifierRoleInput struct {
	Role           string
	DispatchBin    string
	DispatchCommit string
	DispatchCLI    string
	ListenerBin    string
	APIHostBin     string
	SourceTree     identifierSourceTree
	RehearsalImage *identifierRehearsalImage
}

type identifierSeedBuildInput struct {
	Bin        string
	Commit     string
	SourceTree identifierSourceTree
}

type identifierRefusalsInputs struct {
	Mode                  string
	Warning               identifierRoleInput
	Base                  identifierRoleInput
	Head                  identifierRoleInput
	HistoricalBaseSeed    identifierRoleInput
	HistoricalWarningSeed identifierRoleInput
	PreStageSeed          identifierSeedBuildInput
	IssuerBin             string
	EvidenceDir           string
	Manifest              string
	DevSelector           string
	Shard                 string
}

func loadIdentifierRefusalsInputs(t *testing.T) identifierRefusalsInputs {
	t.Helper()
	if strings.TrimSpace(os.Getenv(storetest.DatabaseURLEnv)) == "" {
		t.Fatalf("%s is required (missing inputs fail before any pass)", storetest.DatabaseURLEnv)
	}
	mode := strings.TrimSpace(os.Getenv(idRefModeEnv))
	if mode == "" {
		mode = idRefModeComplete
	}
	switch mode {
	case idRefModeComplete, idRefModeWarningOnly, idRefModeProduction, idRefModeRehearsal:
	default:
		t.Fatalf("%s=%q is invalid; want %q, %q, %q or %q", idRefModeEnv, mode, idRefModeComplete, idRefModeWarningOnly, idRefModeProduction, idRefModeRehearsal)
	}

	in := identifierRefusalsInputs{
		Mode:        mode,
		IssuerBin:   strings.TrimSpace(os.Getenv(idRefIssuerBinEnv)),
		EvidenceDir: strings.TrimSpace(os.Getenv(idRefEvidenceDirEnv)),
		Manifest:    strings.TrimSpace(os.Getenv(idRefManifestEnv)),
		DevSelector: strings.TrimSpace(os.Getenv(idRefDevSelectorEnv)),
		Shard:       strings.TrimSpace(os.Getenv(idRefShardEnv)),
	}
	if in.Shard != "" {
		if !slices.Contains(identifierShards, in.Shard) {
			t.Fatalf("%s=%q is not a shard; the shards are %s", idRefShardEnv, in.Shard, strings.Join(identifierShards, ", "))
		}
		if in.DevSelector != "" {
			t.Fatalf("%s=%q runs a proof shard, and the development selector %s=%q would make it no proof", idRefShardEnv, in.Shard, idRefDevSelectorEnv, in.DevSelector)
		}
	}
	if in.EvidenceDir == "" {
		in.EvidenceDir = t.TempDir()
	}
	if in.IssuerBin != "" {
		in.IssuerBin = requireExecutableFile(t, idRefIssuerBinEnv, in.IssuerBin)
	}

	loadRole := func(role, binEnv, commitEnv, cliEnv, listenerEnv, apihostEnv, treeEnv string) identifierRoleInput {
		commit := strings.TrimSpace(os.Getenv(commitEnv))
		if !idRefFullCommitRe.MatchString(commit) {
			t.Fatalf("%s=%q must be a full 40-char lowercase hex commit SHA for role %s", commitEnv, commit, role)
		}
		apiHostBin := ""
		if apihostEnv != "" {
			apiHostBin = requireExecutableFile(t, apihostEnv, strings.TrimSpace(os.Getenv(apihostEnv)))
		}
		return identifierRoleInput{
			Role:           role,
			DispatchBin:    requireExecutableFile(t, binEnv, strings.TrimSpace(os.Getenv(binEnv))),
			DispatchCommit: commit,
			DispatchCLI:    requireReadableFile(t, cliEnv, strings.TrimSpace(os.Getenv(cliEnv))),
			ListenerBin:    requireExecutableFile(t, listenerEnv, strings.TrimSpace(os.Getenv(listenerEnv))),
			APIHostBin:     apiHostBin,
			SourceTree:     requireSourceTree(t, treeEnv, "role "+role),
		}
	}
	loadSeedBuild := func(label, binEnv, commitEnv, treeEnv string) identifierSeedBuildInput {
		commit := strings.TrimSpace(os.Getenv(commitEnv))
		if !idRefFullCommitRe.MatchString(commit) {
			t.Fatalf("%s=%q must be a full 40-char lowercase hex commit SHA for %s", commitEnv, commit, label)
		}
		return identifierSeedBuildInput{
			Bin:        requireExecutableFile(t, binEnv, strings.TrimSpace(os.Getenv(binEnv))),
			Commit:     commit,
			SourceTree: requireSourceTree(t, treeEnv, label),
		}
	}

	switch mode {
	case idRefModeWarningOnly:
		in.Warning = loadRole("W", idRefWarningBinEnv, idRefWarningCommitEnv, idRefWarningCLIEnv, idRefWarningListenerBinEnv, idRefWAPIHostBinEnv, idRefWarningTreeEnv)
	case idRefModeProduction:
		in.Warning = loadRole("W", idRefWarningBinEnv, idRefWarningCommitEnv, idRefWarningCLIEnv, idRefWarningListenerBinEnv, idRefWAPIHostBinEnv, idRefWarningTreeEnv)
		in.Head = loadRole("P", idRefDispatchBinEnv, idRefDispatchCommitEnv, idRefDispatchCLIEnv, idRefListenerBinEnv, idRefHAPIHostBinEnv, idRefHeadTreeEnv)
		in.PreStageSeed = loadSeedBuild("pre-first-stage seeder", idRefPreStageSeedBinEnv, idRefPreStageSeedCommitEnv, idRefPreStageSeedTreeEnv)
		in.HistoricalBaseSeed = loadRole("HISTORICAL-BASE-SEED", idRefHistoricalBaseSeedBinEnv, idRefHistoricalBaseSeedCommitEnv, idRefHistoricalBaseSeedCLIEnv, idRefHistoricalBaseSeedListenerBinEnv, "", idRefHistoricalBaseSeedTreeEnv)
		in.HistoricalWarningSeed = loadRole("HISTORICAL-WARNING-SEED", idRefHistoricalWarningSeedBinEnv, idRefHistoricalWarningSeedCommitEnv, idRefHistoricalWarningSeedCLIEnv, idRefHistoricalWarningSeedListenerEnv, "", idRefHistoricalWarningSeedTreeEnv)
	case idRefModeRehearsal:
		in.Base = loadRole("B", idRefBaseBinEnv, idRefBaseCommitEnv, idRefBaseCLIEnv, idRefBaseListenerBinEnv, idRefBAPIHostBinEnv, idRefBaseTreeEnv)
		in.Head = loadRole(identifierRehearsalRoleName(), idRefDispatchBinEnv, idRefDispatchCommitEnv, idRefDispatchCLIEnv, idRefListenerBinEnv, idRefHAPIHostBinEnv, idRefHeadTreeEnv)
		in.Head.RehearsalImage = identifierRehearsalLoadImage(t, in.Head)
		in.PreStageSeed = loadSeedBuild("pre-first-stage seeder", idRefPreStageSeedBinEnv, idRefPreStageSeedCommitEnv, idRefPreStageSeedTreeEnv)
		in.HistoricalBaseSeed = in.Base
		// W only writes fixtures here; in.Warning stays empty, so no case compares W.
		in.HistoricalWarningSeed = loadRole("W", idRefWarningBinEnv, idRefWarningCommitEnv, idRefWarningCLIEnv, idRefWarningListenerBinEnv, "", idRefWarningTreeEnv)
	case idRefModeComplete:
		in.Warning = loadRole("W", idRefWarningBinEnv, idRefWarningCommitEnv, idRefWarningCLIEnv, idRefWarningListenerBinEnv, idRefWAPIHostBinEnv, idRefWarningTreeEnv)
		in.Base = loadRole("B", idRefBaseBinEnv, idRefBaseCommitEnv, idRefBaseCLIEnv, idRefBaseListenerBinEnv, idRefBAPIHostBinEnv, idRefBaseTreeEnv)
		in.Head = loadRole("H", idRefDispatchBinEnv, idRefDispatchCommitEnv, idRefDispatchCLIEnv, idRefListenerBinEnv, idRefHAPIHostBinEnv, idRefHeadTreeEnv)
		in.PreStageSeed = loadSeedBuild("pre-first-stage seeder", idRefPreStageSeedBinEnv, idRefPreStageSeedCommitEnv, idRefPreStageSeedTreeEnv)
		in.HistoricalBaseSeed = in.Base
		in.HistoricalWarningSeed = in.Warning
	}
	return in
}

func requireExecutableFile(t *testing.T, envName, raw string) string {
	t.Helper()
	if raw == "" {
		t.Fatalf("%s is required and must name an executable file", envName)
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		t.Fatalf("%s: %v", envName, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		t.Fatalf("%s=%s: %v", envName, abs, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("%s=%s is not an executable regular file", envName, abs)
	}
	return abs
}

func requireReadableFile(t *testing.T, envName, raw string) string {
	t.Helper()
	if raw == "" {
		t.Fatalf("%s is required and must name a readable file", envName)
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		t.Fatalf("%s: %v", envName, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		t.Fatalf("%s=%s: %v", envName, abs, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("%s=%s is not a regular file", envName, abs)
	}
	return abs
}

func hashFileSHA256(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s for sha256: %v", path, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatalf("hash %s: %v", path, err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func verifyRunningProcessExecutable(t *testing.T, label string, pid int, binaryPath string) string {
	t.Helper()
	wantSHA := hashFileSHA256(t, binaryPath)
	if runtime.GOOS == "linux" {
		procExe := fmt.Sprintf("/proc/%d/exe", pid)
		gotSHA := hashFileSHA256(t, procExe)
		if gotSHA != wantSHA {
			t.Fatalf("%s pid=%d /proc/%d/exe sha256=%s differs from binary %s sha256=%s", label, pid, pid, gotSHA, binaryPath, wantSHA)
		}
	}
	return wantSHA
}

type listenerProxyCall struct {
	Method string
	Path   string
	Status int

	Request *identifierCapturedRequest `json:"-"`
	// Answer is the body the listener answered a send with (POST /v1/messages/send), which an R4
	// fault proxy keeps for the sends it forwards (r4NativeFaultProxy).
	Answer []byte `json:"-"`
}

type listenerCutRule struct {
	method     string
	pathPrefix string
	afterCount int
	seen       int
	fired      chan struct{}
}

// identifierListenerProxy fronts a real native envoy-listener so tests count every
// request/send and can arm a deterministic count/barrier-triggered cut after N reads.
type identifierListenerProxy struct {
	server         *httptest.Server
	inventoryCalls []listenerProxyCall
	mu             sync.Mutex
	calls          []listenerProxyCall
	totalRequests  atomic.Int64
	sendRequests   atomic.Int64
	cutRule        *listenerCutRule
	// sends is each send the listener answered (POST /v1/messages/send), in order
	// (identifierListenerSend); sendChange is closed and replaced at each, so a wait for one wakes
	// on the send itself.
	sends      []identifierListenerSend
	sendChange chan struct{}
	// holds are the send holds a case armed, by target session (HoldSends).
	holds map[string]*identifierSendHold
	// interestHolds are the interests-read holds a case armed, by subject (HoldInterestsUntil).
	interestHolds map[string]*identifierInterestHold
}

// identifierSendHold keeps each send to one session from the listener until the case that armed
// it releases it; reached records that a send arrived while it held.
type identifierSendHold struct {
	release chan struct{}
	once    sync.Once
	reached atomic.Bool
}

// HoldSends holds every send to session at the proxy, before it reaches the listener, until the
// returned release runs: a case arms it before a request whose delivery runs detached from the
// request, and releases it once it has read that request's answer, so the delivery's send and the
// rows it writes always come after the answer. Release reports whether a send had arrived and
// waited; a second call releases nothing more.
func (lp *identifierListenerProxy) HoldSends(session string) (release func() (held bool)) {
	hold := &identifierSendHold{release: make(chan struct{})}
	lp.mu.Lock()
	if lp.holds == nil {
		lp.holds = map[string]*identifierSendHold{}
	}
	lp.holds[session] = hold
	lp.mu.Unlock()
	return func() bool {
		hold.once.Do(func() {
			lp.mu.Lock()
			if lp.holds[session] == hold {
				delete(lp.holds, session)
			}
			lp.mu.Unlock()
			close(hold.release)
		})
		return hold.reached.Load()
	}
}

// heldSend is the hold armed for sends to target, nil where none is, marking that a send arrived.
func (lp *identifierListenerProxy) heldSend(target string) *identifierSendHold {
	lp.mu.Lock()
	defer lp.mu.Unlock()
	hold := lp.holds[target]
	if hold != nil {
		hold.reached.Store(true)
	}
	return hold
}

// identifierInterestHold keeps each interests read of one subject from the listener until settled
// reports its fact, polled while the read waits, or bound has passed since the read arrived;
// reached records that a read arrived, and failed why a wait ended without the fact.
type identifierInterestHold struct {
	bound   time.Duration
	settled func(context.Context) (bool, error)
	reached atomic.Bool
	mu      sync.Mutex
	failed  error
}

// HoldInterestsUntil holds every interests read of subject (GET /v1/interests/?subject=,
// envoy.Client.ListInterests) at the proxy, before it reaches the listener, until settled reports
// true or bound passes from the read's arrival. A case arms it before a write whose answer reads
// the interests of its event's owner subjects after the write committed and before it reads a row
// a detached writer settles (writeRecipients, api/write_recipients.go:245-273 at B d00d0711 and
// H), so the answer reads that row as the detached writer left it. The returned result, called
// once the answer is read, disarms the hold and reports whether a read waited and, where a wait
// ended without the fact, why.
func (lp *identifierListenerProxy) HoldInterestsUntil(subject string, bound time.Duration, settled func(context.Context) (bool, error)) (result func() (held bool, err error)) {
	hold := &identifierInterestHold{bound: bound, settled: settled}
	lp.mu.Lock()
	if lp.interestHolds == nil {
		lp.interestHolds = map[string]*identifierInterestHold{}
	}
	lp.interestHolds[subject] = hold
	lp.mu.Unlock()
	return func() (bool, error) {
		lp.mu.Lock()
		if lp.interestHolds[subject] == hold {
			delete(lp.interestHolds, subject)
		}
		lp.mu.Unlock()
		hold.mu.Lock()
		defer hold.mu.Unlock()
		return hold.reached.Load(), hold.failed
	}
}

// heldInterests is the hold armed for interests reads of subject, nil where none is, marking that
// a read arrived.
func (lp *identifierListenerProxy) heldInterests(subject string) *identifierInterestHold {
	lp.mu.Lock()
	defer lp.mu.Unlock()
	hold := lp.interestHolds[subject]
	if hold != nil {
		hold.reached.Store(true)
	}
	return hold
}

// await waits, for the read whose context is ctx, until the hold's fact holds, recording why where
// the read ended or the bound passed first.
func (h *identifierInterestHold) await(ctx context.Context) {
	deadline := time.Now().Add(h.bound)
	for {
		ok, err := h.settled(ctx)
		if err == nil && ok {
			return
		}
		if !time.Now().Before(deadline) {
			h.fail(fmt.Errorf("the fact the interests read waits for did not hold within %s (last read error: %v)", h.bound, err))
			return
		}
		select {
		case <-ctx.Done():
			h.fail(fmt.Errorf("the held interests read ended before its fact held: %w", ctx.Err()))
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (h *identifierInterestHold) fail(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failed == nil {
		h.failed = err
	}
}

// TestIdentifierListenerProxyHoldsASendUntilReleased holds the proxy's send hold: a send to the held
// session reaches the listener only after the release, which then reports it held, while a send to
// another session passes at once; a hold no send reached reports none.
func TestIdentifierListenerProxyHoldsASendUntilReleased(t *testing.T) {
	var reached atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		_, _ = io.WriteString(w, `{"status":"sent"}`)
	}))
	t.Cleanup(upstream.Close)
	proxy := startIdentifierListenerProxy(t, upstream.URL)
	client := &http.Client{Timeout: 10 * time.Second}
	send := func(session string) <-chan int {
		done := make(chan int, 1)
		go func() {
			resp, err := client.Post(proxy.URL()+"/v1/messages/send", "application/json", strings.NewReader(`{"target_session":"`+session+`"}`))
			if err != nil {
				done <- 0
				return
			}
			_ = resp.Body.Close()
			done <- resp.StatusCode
		}()
		return done
	}
	release := proxy.HoldSends("ses-held")
	held := send("ses-held")
	if status := <-send("ses-other"); status != http.StatusOK || reached.Load() != 1 {
		t.Fatalf("a send to another session must pass at once: status=%d reached=%d", status, reached.Load())
	}
	select {
	case status := <-held:
		t.Fatalf("the held send answered %d before its release", status)
	case <-time.After(200 * time.Millisecond):
	}
	if !release() {
		t.Error("the release must report the send it held")
	}
	if status := <-held; status != http.StatusOK || reached.Load() != 2 {
		t.Fatalf("the held send must reach the listener after its release: status=%d reached=%d", status, reached.Load())
	}
	if proxy.HoldSends("ses-idle")() {
		t.Error("a hold no send reached must report none")
	}
}

// TestIdentifierListenerProxyHoldsAnInterestsReadUntilItsFact holds the proxy's interests-read
// hold: a read of the held subject reaches the listener only once the hold's fact holds, and the
// result then reports it held with no failure, while a read of another subject passes at once; a
// read whose fact never holds goes on once the bound passes and the result names the failure; a
// hold no read reached reports none.
func TestIdentifierListenerProxyHoldsAnInterestsReadUntilItsFact(t *testing.T) {
	var reached atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(upstream.Close)
	proxy := startIdentifierListenerProxy(t, upstream.URL)
	client := &http.Client{Timeout: 10 * time.Second}
	read := func(subject string) <-chan int {
		done := make(chan int, 1)
		go func() {
			resp, err := client.Get(proxy.URL() + "/v1/interests/?subject=" + url.QueryEscape(subject))
			if err != nil {
				done <- 0
				return
			}
			_ = resp.Body.Close()
			done <- resp.StatusCode
		}()
		return done
	}
	const subject = "notifications.dispatch.issue.K-1.comment.created"
	var settled atomic.Bool
	asked := make(chan struct{}, 1)
	result := proxy.HoldInterestsUntil(subject, time.Minute, func(context.Context) (bool, error) {
		select {
		case asked <- struct{}{}:
		default:
		}
		return settled.Load(), nil
	})
	held := read(subject)
	if status := <-read("notifications.dispatch.issue.K-2.comment.created"); status != http.StatusOK || reached.Load() != 1 {
		t.Fatalf("a read of another subject must pass at once: status=%d reached=%d", status, reached.Load())
	}
	<-asked
	if reached.Load() != 1 {
		t.Fatalf("the held read reached the listener before its fact held: reached=%d", reached.Load())
	}
	settled.Store(true)
	if status := <-held; status != http.StatusOK || reached.Load() != 2 {
		t.Fatalf("the held read must reach the listener once its fact holds: status=%d reached=%d", status, reached.Load())
	}
	if wasHeld, err := result(); !wasHeld || err != nil {
		t.Errorf("the result must report the read it held, with no failure: held=%t err=%v", wasHeld, err)
	}
	never := proxy.HoldInterestsUntil(subject, 100*time.Millisecond, func(context.Context) (bool, error) { return false, nil })
	if status := <-read(subject); status != http.StatusOK {
		t.Fatalf("a read whose fact never holds must go on once the bound passes: status=%d", status)
	}
	if wasHeld, err := never(); !wasHeld || err == nil {
		t.Errorf("the result must name the bound the held read passed: held=%t err=%v", wasHeld, err)
	}
	if wasHeld, err := proxy.HoldInterestsUntil("notifications.dispatch.issue.K-3.comment.created", time.Minute, func(context.Context) (bool, error) { return true, nil })(); wasHeld || err != nil {
		t.Errorf("a hold no read reached must report none: held=%t err=%v", wasHeld, err)
	}
}

// identifierListenerSend is a send the listener answered: the session its body targets, and the
// status and body of the listener's answer, by which a wake it owes is judged
// (identifierSendOwesWake).
type identifierListenerSend struct {
	Target string
	Status int
	Answer []byte
}

// SendMark is how many sends the listener has answered through the proxy.
func (lp *identifierListenerProxy) SendMark() int {
	lp.mu.Lock()
	defer lp.mu.Unlock()
	return len(lp.sends)
}

// Sends is each send the listener answered from the mark'th on, as it stands, and a channel closed
// at the next.
func (lp *identifierListenerProxy) Sends(mark int) ([]identifierListenerSend, <-chan struct{}) {
	lp.mu.Lock()
	defer lp.mu.Unlock()
	return slices.Clone(lp.sends[min(mark, len(lp.sends)):]), lp.sendChange
}

func startIdentifierListenerProxy(t *testing.T, targetURL string) *identifierListenerProxy {
	t.Helper()
	return startIdentifierProxy(t, targetURL, false)
}

// startIdentifierBlobProxy is the proxy in front of a stack's blob stand-in. Its answers carry no
// Date: the AWS SDK signs each call at its own clock plus the skew it measured from the Date of an
// earlier answer (aws/middleware RecordResponseTiming), and the stand-in's Date has one-second
// resolution, so a measured skew could date a call's X-Amz-Date up to a second before its capture
// window. With no Date the SDK measures none, and each call is signed at Dispatch's own clock.
func startIdentifierBlobProxy(t *testing.T, targetURL string) *identifierListenerProxy {
	t.Helper()
	return startIdentifierProxy(t, targetURL, true)
}

func startIdentifierProxy(t *testing.T, targetURL string, dateless bool) *identifierListenerProxy {
	t.Helper()
	parsed, err := url.Parse(targetURL)
	if err != nil {
		t.Fatalf("parse listener target %s: %v", targetURL, err)
	}
	lp := &identifierListenerProxy{sendChange: make(chan struct{})}
	rp := httputil.NewSingleHostReverseProxy(parsed)
	if dateless {
		rp.ModifyResponse = func(resp *http.Response) error {
			resp.Header.Del("Date")
			return nil
		}
	}
	lp.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if dateless {
			// A nil value keeps net/http from adding a Date of its own.
			w.Header()["Date"] = nil
		}
		var request *identifierCapturedRequest
		if idRefEffectCapture.Load() {
			request = captureIdentifierHTTPRequest(r)
		}
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		var send *identifierListenerSend
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			var in struct {
				TargetSession string `json:"target_session"`
			}
			_ = json.Unmarshal(body, &in)
			send = &identifierListenerSend{Target: in.TargetSession}
			rec.body = &bytes.Buffer{}
		}
		defer func() {
			if request == nil {
				return
			}
			lp.mu.Lock()
			lp.inventoryCalls = append(lp.inventoryCalls, listenerProxyCall{Method: r.Method, Path: r.URL.Path, Status: rec.status, Request: request})
			lp.mu.Unlock()
		}()
		lp.totalRequests.Add(1)
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/messages") {
			lp.sendRequests.Add(1)
		}
		if lp.shouldCut(r) {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					rec.status = 0
					_ = conn.Close()
					return
				}
			}
			rec.WriteHeader(http.StatusBadGateway)
			return
		}
		if send != nil {
			if hold := lp.heldSend(send.Target); hold != nil {
				select {
				case <-hold.release:
				case <-r.Context().Done():
					rec.status = 0
					return
				}
			}
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/interests/" {
			if hold := lp.heldInterests(r.URL.Query().Get("subject")); hold != nil {
				hold.await(r.Context())
			}
		}
		rp.ServeHTTP(rec, r)
		lp.mu.Lock()
		lp.calls = append(lp.calls, listenerProxyCall{Method: r.Method, Path: r.URL.Path, Status: rec.status})
		if send != nil {
			send.Status, send.Answer = rec.status, rec.body.Bytes()
			lp.sends = append(lp.sends, *send)
			close(lp.sendChange)
			lp.sendChange = make(chan struct{})
		}
		lp.mu.Unlock()
	}))
	t.Cleanup(lp.server.Close)
	return lp
}

// TestIdentifierBlobProxyAnswersWithoutDate holds the blob stand-in's proxy to answers that carry
// no Date, from which the AWS SDK measures no clock skew, while the listener's proxy passes its
// upstream's Date on.
func TestIdentifierBlobProxyAnswersWithoutDate(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "stored")
	}))
	t.Cleanup(upstream.Close)
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	for _, c := range []struct {
		name  string
		proxy *identifierListenerProxy
		date  bool
	}{
		{"blob", startIdentifierBlobProxy(t, upstream.URL), false},
		{"listener", startIdentifierListenerProxy(t, upstream.URL), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			resp, err := client.Get(c.proxy.URL() + "/" + idRefBlobBucket + "/object")
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil || resp.StatusCode != http.StatusOK || string(body) != "stored" {
				t.Fatalf("status=%d body=%q err=%v, want the upstream's 200 stored", resp.StatusCode, body, err)
			}
			if _, has := resp.Header["Date"]; has != c.date {
				t.Errorf("answer carries Date=%v (%q), want %v", has, resp.Header.Get("Date"), c.date)
			}
		})
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	// body, where set, keeps a copy of what the answer writes.
	body *bytes.Buffer
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(p []byte) (int, error) {
	if s.body != nil {
		s.body.Write(p)
	}
	return s.ResponseWriter.Write(p)
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// ArmCutAfter drops the connection deterministically once afterCount matching requests
// have already passed; callers wait on the returned channel instead of sleeping.
func (lp *identifierListenerProxy) ArmCutAfter(method, pathPrefix string, afterCount int) <-chan struct{} {
	lp.mu.Lock()
	defer lp.mu.Unlock()
	fired := make(chan struct{})
	lp.cutRule = &listenerCutRule{
		method:     method,
		pathPrefix: pathPrefix,
		afterCount: afterCount,
		fired:      fired,
	}
	return fired
}

func (lp *identifierListenerProxy) ClearCut() {
	lp.mu.Lock()
	defer lp.mu.Unlock()
	lp.cutRule = nil
}

func (lp *identifierListenerProxy) shouldCut(r *http.Request) bool {
	lp.mu.Lock()
	defer lp.mu.Unlock()
	rule := lp.cutRule
	if rule == nil {
		return false
	}
	if (rule.method == "" || rule.method == r.Method) && strings.HasPrefix(r.URL.Path, rule.pathPrefix) {
		rule.seen++
		if rule.seen > rule.afterCount {
			select {
			case <-rule.fired:
			default:
				close(rule.fired)
			}
			return true
		}
	}
	return false
}

func (lp *identifierListenerProxy) URL() string { return lp.server.URL }

type nativeListenerProcess struct {
	*cmdtest.Process
	port      int
	binarySHA string
	// label names the listener: envoy-listener-<label> in a failure, listener-<label> in the
	// private store.
	label string
	// enforcing is whether the listener serves an enforcement build's stack
	// (identifierEnforcingRole), and rig is the run whose protected tokens its output is scanned
	// for (keepOutput).
	enforcing bool
	rig       *identifierSharedRig
	// store keeps the listener's output, nil where the run keeps no private store.
	store *identifierPrivateAnswerStore
	// dumpSent is set once the harness has sent the listener SIGQUIT for its goroutine dump, which
	// ends it; dump says where that dump went once dumpOnce has run (goroutineDump).
	dumpSent atomic.Bool
	dumpOnce sync.Once
	dump     string
}

func (l *nativeListenerProcess) url(path string) string {
	return "http://127.0.0.1:" + strconv.Itoa(l.port) + path
}

func (l *nativeListenerProcess) name() string { return "envoy-listener-" + l.label }

// identifierNativeListeners is every native listener process this test process started
// (nativeListenerProcess.start), by the address it serves on, 127.0.0.1:<port>, until it exits, or
// until its test ends where the harness ended it for its goroutine dump: the end of a harness call
// that fails finds there the exact process it called (identifierListenerCallFailure).
var identifierNativeListeners sync.Map

// identifierListenerDumpWait is how long a native listener has to write its goroutine dump and exit
// once the harness has sent it SIGQUIT. The Go runtime does both at once; the bound is for a
// process too stuck to take the signal.
const identifierListenerDumpWait = 15 * time.Second

// identifierListenerStderrHeld is whether a protected token in the output of an enforcement build's
// native listener fails the run, as one in its Dispatch process's stderr does at its stop
// (identifierScanStoppedStderr). A listener's output is diagnostic evidence outside the leak scan's
// scope, so its scan's counts are logged and the output is kept in the private store, failing
// nothing.
const identifierListenerStderrHeld = false

func startNativeListenerProcess(t *testing.T, role string, input identifierRoleInput, natsURL string, rig *identifierSharedRig, extraEnv ...string) *nativeListenerProcess {
	t.Helper()
	bustest.ProvisionURL(t, natsURL, 1)
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(input.ListenerBin)
	home := t.TempDir()
	cmd.Dir = home
	cmd.Env = append([]string{
		"HOME=" + home,
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=idref-" + strings.ToLower(role),
		"NATS_URLS=" + natsURL,
		"ENVOY_API_TOKEN=" + idRefListenerAPIToken,
		"ENVOY_OIDC_ISSUER=" + rig.issuerURL,
		"ENVOY_OIDC_AUDIENCE=" + idRefListenerAudience,
		"ENVOY_DISPATCH_PRINCIPAL=" + idRefDispatchPrincipal,
		// The listener stores an absent agent's wake before acknowledging its delivery,
		// rather than leaving that write for the production 60s retry window.
		"ENVOY_UNPLACEABLE_RETRY_WINDOW=0s",
		"ENVOY_CONSUMER_NAMES=fixed",
	}, extraEnv...)
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	proc := newNativeListenerProcess(t, role, input, rig, cmd, held.Port)
	waitNativeListenerHealthy(t, role, proc, input.ListenerBin)
	return proc
}

// newNativeListenerProcess starts cmd, which serves on port, as the native listener of the stack
// label names, a stack of input's build, whose output is scanned for rig's protected tokens and
// kept in the run's private store (start).
func newNativeListenerProcess(t *testing.T, label string, input identifierRoleInput, rig *identifierSharedRig, cmd *exec.Cmd, port int) *nativeListenerProcess {
	t.Helper()
	store, _ := identifierPrivateAnswersGlobal()
	l := &nativeListenerProcess{port: port, label: label, enforcing: identifierEnforcingRole(input.Role), rig: rig, store: store}
	l.start(t, cmd)
	return l
}

// start starts cmd as l and records it in identifierNativeListeners. Once t ends and the process
// has exited, it keeps the listener's whole output (keepOutput).
func (l *nativeListenerProcess) start(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	addr := "127.0.0.1:" + strconv.Itoa(l.port)
	// Registered before cmdtest.StartThen registers its own cleanup, so it runs after that one has
	// ended the process, when the output is whole.
	t.Cleanup(func() {
		identifierNativeListeners.CompareAndDelete(addr, l)
		if l.Process == nil {
			return
		}
		if _, err := l.keepOutput(t, "listener-"+l.label, l.Output.String()); err != nil {
			t.Errorf("%s output not kept in the private store: %v", l.name(), err)
		}
	})
	l.Process = cmdtest.StartThen(t, l.name(), cmd, func() {
		if !l.dumpSent.Load() {
			identifierNativeListeners.CompareAndDelete(addr, l)
		}
	})
	identifierNativeListeners.Store(addr, l)
	select {
	case <-l.Exited:
		identifierNativeListeners.CompareAndDelete(addr, l)
	default:
	}
}

// keepOutput scans raw, output of the listener under label, for every token the run protected
// (identifierStderrLeaks), logs the scan's counts, fails t on a finding only where
// identifierListenerStderrHeld holds an enforcement build's listener to it, and keeps raw, every
// byte as written, in the private store (identifierPrivateAnswerStore.retainStderr). It answers
// the kept file's path, "" where the run keeps no private store.
func (l *nativeListenerProcess) keepOutput(t testing.TB, label, raw string) (string, error) {
	t.Helper()
	var tokens []identifierSideTokenPair
	if l.rig != nil {
		tokens = l.rig.protectedTokens()
	}
	lines := strings.Split(raw, "\n")
	var findings []identifierLeakFinding
	if len(tokens) > 0 {
		findings = identifierStderrLeaks(label, lines, tokens, nil)
	}
	t.Logf("scanned %s output: %d lines sha256=%s protected_token_pairs=%d findings=%d", label, len(lines), sha256HexString(raw), len(tokens), len(findings))
	if identifierListenerStderrHeld && l.enforcing && len(findings) != 0 {
		t.Errorf("%s output leaked a protected identifier: %s", label, formatLeakFindingsSummary(findings))
	}
	if l.store == nil {
		return "", nil
	}
	return l.store.retainStderr(label, raw)
}

// goroutineDump sends SIGQUIT to the listener's own process, on which the Go runtime writes every
// goroutine's stack to the listener's stderr and exits with status 2, waits up to
// identifierListenerDumpWait for that exit, and keeps what the listener wrote after the signal
// (keepOutput), or logs it where the run keeps no private store. It answers where the dump went.
// The dump ends the listener, so it is taken once: every later call answers the first one's words.
func (l *nativeListenerProcess) goroutineDump(t testing.TB) string {
	t.Helper()
	l.dumpOnce.Do(func() {
		pid := l.Cmd.Process.Pid
		from := l.Output.Len()
		l.dumpSent.Store(true)
		if err := l.Cmd.Process.Signal(syscall.SIGQUIT); err != nil {
			l.dumpSent.Store(false)
			l.dump = fmt.Sprintf("no goroutine dump: SIGQUIT to pid %d: %v", pid, err)
			return
		}
		ended := fmt.Sprintf("it had not exited %s after SIGQUIT to pid %d", identifierListenerDumpWait, pid)
		select {
		case <-l.Exited:
			ended = fmt.Sprintf("SIGQUIT to pid %d ended it (%s)", pid, l.Cmd.ProcessState)
		case <-time.After(identifierListenerDumpWait):
		}
		dump := l.Output.String()[from:]
		kept, err := l.keepOutput(t, "listener-"+l.label+"-goroutines", dump)
		switch {
		case err != nil:
			l.dump = fmt.Sprintf("%s; its goroutine dump was not kept: %v", ended, err)
		case kept == "":
			t.Logf("%s goroutine dump, logged here since the run keeps no private store:\n%s", l.name(), dump)
			l.dump = ended + "; its goroutine dump is logged above"
		default:
			l.dump = fmt.Sprintf("%s; its goroutine dump is kept in %s", ended, kept)
		}
	})
	return l.dump
}

// identifierNativeListenerAt is the native listener identifierNativeListeners holds for target's
// address, nil for any other target.
func identifierNativeListenerAt(target string) *nativeListenerProcess {
	u, err := url.Parse(target)
	if err != nil {
		return nil
	}
	found, _ := identifierNativeListeners.Load(u.Host)
	l, _ := found.(*nativeListenerProcess)
	return l
}

// identifierTimedOut reports whether err says a call's own time ran out: the client's timeout
// before the answer's headers or within its body, or a context's deadline.
func identifierTimedOut(err error) bool {
	var timeout net.Error
	return errors.As(err, &timeout) && timeout.Timeout()
}

// identifierTimeoutMarker begins the error text of a harness call that identifierTimedOut judged a
// timeout, so a reader of the failure tells a timeout by the harness's word, never by Go's
// wording of it, which varies with where the deadline ends the request.
const identifierTimeoutMarker = "timed out: "

// identifierCallError is err as a harness call's failure states it, marked where it is a timeout.
func identifierCallError(err error) string {
	if identifierTimedOut(err) {
		return identifierTimeoutMarker + err.Error()
	}
	return err.Error()
}

// identifierListenerCallFailure is the failure of a harness HTTP call to a native listener that
// failed with err, which its caller reports once: t.Fatal on the test's goroutine, t.Error off it.
// Where err is a timeout and target is a listener this test process runs, it first takes that
// listener's goroutine dump (goroutineDump) and then answers a failure naming the call, the
// listener, its pid and the marked error (identifierCallError); where the harness has already
// ended target's listener for its dump, it answers one naming that end. It answers "" for any
// other call or error, which its caller fails as it fails any call.
func identifierListenerCallFailure(t testing.TB, method, target string, err error) string {
	t.Helper()
	l := identifierNativeListenerAt(target)
	switch {
	case l == nil:
		return ""
	case l.dumpSent.Load():
		return fmt.Sprintf("%s %s: %v; %s was ended for its goroutine dump after an earlier call to it timed out: %s", method, target, err, l.name(), l.goroutineDump(t))
	case !identifierTimedOut(err):
		return ""
	}
	dump := l.goroutineDump(t)
	return fmt.Sprintf("%s %s: %s (pid %d) did not answer: %s; %s", method, target, l.name(), l.Cmd.Process.Pid, identifierCallError(err), dump)
}

// identifierListenerHealthReading is waitNativeListenerHealthy's last reading, which its wait
// formats only as it gives up: the failure identifierListenerCallFailure answers for the last error,
// with the listener's goroutine dump where that call timed out, or else the error and the
// listener's output.
type identifierListenerHealthReading struct {
	t    testing.TB
	proc *nativeListenerProcess
	err  error
}

func (r identifierListenerHealthReading) String() string {
	if failure := identifierListenerCallFailure(r.t, http.MethodGet, r.proc.url("/healthz"), r.err); failure != "" {
		return failure
	}
	return fmt.Sprintf("%v\n%s", r.err, r.proc.Output.String())
}

func waitNativeListenerHealthy(t *testing.T, role string, proc *nativeListenerProcess, binary string) {
	t.Helper()
	client := &http.Client{Timeout: 2 * time.Second}
	testwait.Until(t, "native listener "+role+" to become healthy", func() (identifierListenerHealthReading, bool) {
		select {
		case <-proc.Exited:
			t.Fatalf("native listener %s exited before healthy:\n%s", role, proc.Output.String())
		default:
		}
		resp, err := client.Get(proc.url("/healthz"))
		if err != nil {
			return identifierListenerHealthReading{t: t, proc: proc, err: err}, false
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			hz, parseErr := parseNativeListenerHealthz(body)
			if parseErr == nil && hz.Status == "healthy" && hz.OIDC && hz.SessionCacheReady {
				return identifierListenerHealthReading{}, true
			}
			err = fmt.Errorf("healthz not ready: status=%d err=%v body=%s", resp.StatusCode, parseErr, string(body))
		} else {
			err = fmt.Errorf("healthz HTTP %d: %s", resp.StatusCode, string(body))
		}
		return identifierListenerHealthReading{t: t, proc: proc, err: err}, false
	})
	proc.binarySHA = verifyRunningProcessExecutable(t, "envoy-listener-"+role, proc.Cmd.Process.Pid, binary)
}

// identifierStandInListener starts a stand-in for a native listener under label, whose output is
// scanned for rig's tokens and kept in store: a shell that holds the listening socket the harness
// hands a listener and never accepts on it, so a call to it connects and is never answered. It
// prints first, and on SIGQUIT prints a goroutine header and exits 2, as the Go runtime does.
func identifierStandInListener(t *testing.T, label, first string, rig *identifierSharedRig, store *identifierPrivateAnswerStore) *nativeListenerProcess {
	t.Helper()
	held := cmdtest.HoldPort(t)
	// The sleep closes the socket and the output it inherits, so the shell's exit closes both.
	cmd := exec.Command("sh", "-c", `trap 'echo "goroutine 1 [stand-in]:"; exit 2' QUIT
echo "$0"
while :; do sleep 1 3>&- >/dev/null 2>&1 & wait $!; done`, first)
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	l := &nativeListenerProcess{port: held.Port, label: label, rig: rig, store: store}
	l.start(t, cmd)
	l.WaitForOutput(t, first)
	return l
}

// identifierFailureWitness is a TB that hands the text of each failure to failed, and of each log
// line to logged, before it passes them on, so a control reads what a helper reported and what had
// happened by then.
type identifierFailureWitness struct {
	testing.TB
	failed, logged func(string)
}

func (w *identifierFailureWitness) witness(text string) {
	if w.failed != nil {
		w.failed(text)
	}
}

func (w *identifierFailureWitness) Error(args ...any) {
	w.witness(fmt.Sprint(args...))
	w.TB.Error(args...)
}

func (w *identifierFailureWitness) Errorf(format string, args ...any) {
	w.witness(fmt.Sprintf(format, args...))
	w.TB.Errorf(format, args...)
}

func (w *identifierFailureWitness) Fatal(args ...any) {
	w.witness(fmt.Sprint(args...))
	w.TB.Fatal(args...)
}

func (w *identifierFailureWitness) Fatalf(format string, args ...any) {
	w.witness(fmt.Sprintf(format, args...))
	w.TB.Fatalf(format, args...)
}

func (w *identifierFailureWitness) Logf(format string, args ...any) {
	if w.logged != nil {
		w.logged(fmt.Sprintf(format, args...))
	}
	w.TB.Logf(format, args...)
}

// TestIdentifierTimedOutListenerCallDumpsThatListenerFirst holds a harness call to a native
// listener that times out to identifierListenerCallFailure: against a stand-in listener that never
// answers, the call fails exactly once, naming the listener and its pid, after that listener's
// goroutine dump is kept in the private store; SIGQUIT reached that process alone, which exited 2,
// and not a second stand-in; a later call to the ended listener fails once, naming its dump; and
// once the test that started the listener ends, its whole output is kept beside the dump.
func TestIdentifierTimedOutListenerCallDumpsThatListenerFirst(t *testing.T) {
	store, err := newIdentifierPrivateAnswerStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rig := &identifierSharedRig{}
	rig.protectTokens(identifierSideTokenPair{FieldID: "session_id", Left: "IDREFDUMPA", Right: "IDREFDUMPB"})
	client := &http.Client{Transport: identifierOneConnectionEach{}, Timeout: 200 * time.Millisecond}
	dumpFile := filepath.Join(store.dir, "private-stderr-listener-stand-in-goroutines-1.log")
	t.Run("stand-in", func(t *testing.T) {
		called := identifierStandInListener(t, "stand-in", "stand-in listening IDREFDUMPA", rig, store)
		bystander := identifierStandInListener(t, "bystander", "bystander listening", rig, store)
		var failures []string
		call := func() int {
			return identifierRunSoftly(t, func(tb testing.TB) {
				witness := &identifierFailureWitness{TB: tb, failed: func(msg string) {
					_, err := os.Stat(dumpFile)
					failures = append(failures, fmt.Sprintf("dump kept=%t: %s", err == nil, msg))
				}}
				doHTTPRequest(witness, client, http.MethodGet, called.url("/v1/sessions"), "", nil, "")
			})
		}
		if n := call(); n != 1 || len(failures) != 1 {
			t.Fatalf("the timed-out call failed %d check(s) with %q, want one failure", n, failures)
		}
		want := fmt.Sprintf("dump kept=true: GET %s: envoy-listener-stand-in (pid %d) did not answer: %s", called.url("/v1/sessions"), called.Cmd.Process.Pid, identifierTimeoutMarker)
		if !strings.HasPrefix(failures[0], want) || !strings.HasSuffix(failures[0], "; its goroutine dump is kept in "+dumpFile) {
			t.Fatalf("failure %q, want it to begin %q and name the dump file it was kept in", failures[0], want)
		}
		if dump, err := os.ReadFile(dumpFile); err != nil || string(dump) != "goroutine 1 [stand-in]:\n" {
			t.Fatalf("dump file holds %q (%v), want what the listener wrote after SIGQUIT alone", dump, err)
		}
		select {
		case <-called.Exited:
			if code := called.Cmd.ProcessState.ExitCode(); code != 2 {
				t.Fatalf("the called listener exited %d after SIGQUIT, want 2", code)
			}
		default:
			t.Fatal("the called listener is still running after its dump")
		}
		select {
		case <-bystander.Exited:
			t.Fatal("a listener the call did not reach exited: SIGQUIT must go to the called process alone")
		default:
		}
		if n := call(); n != 1 || len(failures) != 2 || !strings.Contains(failures[1], "; envoy-listener-stand-in was ended for its goroutine dump after an earlier call to it timed out: SIGQUIT to pid ") {
			t.Fatalf("a call after the dump failed %d check(s) with %q, want one naming the dump", n, failures)
		}
	})
	kept := filepath.Join(store.dir, "private-stderr-listener-stand-in-1.log")
	if whole, err := os.ReadFile(kept); err != nil || string(whole) != "stand-in listening IDREFDUMPA\ngoroutine 1 [stand-in]:\n" {
		t.Fatalf("%s holds %q (%v), want the listener's whole output once its test ended", kept, whole, err)
	}
}

// TestIdentifierTimedOutCallToAnotherServerTakesNoDump holds identifierListenerCallFailure to the
// native listeners alone: a call that times out against a server that never answers and is no
// native listener fails as doHTTPRequest fails any call, with no dump kept, and a running stand-in
// listener gets no signal.
func TestIdentifierTimedOutCallToAnotherServerTakesNoDump(t *testing.T) {
	store, err := newIdentifierPrivateAnswerStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	listener := identifierStandInListener(t, "running", "running listener", nil, store)
	release := make(chan struct{})
	silent := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(silent.Close)
	t.Cleanup(func() { close(release) })
	client := &http.Client{Transport: identifierOneConnectionEach{}, Timeout: 200 * time.Millisecond}
	var failures []string
	n := identifierRunSoftly(t, func(tb testing.TB) {
		witness := &identifierFailureWitness{TB: tb, failed: func(msg string) { failures = append(failures, msg) }}
		doHTTPRequest(witness, client, http.MethodGet, silent.URL+"/v1/sessions", "", nil, "")
	})
	if want := "GET " + silent.URL + "/v1/sessions: " + identifierTimeoutMarker; n != 1 || len(failures) != 1 || !strings.HasPrefix(failures[0], want) || strings.Contains(failures[0], "goroutine dump") {
		t.Fatalf("the timed-out call failed %d check(s) with %q, want doHTTPRequest's own timeout failure, beginning %q", n, failures, want)
	}
	select {
	case <-listener.Exited:
		t.Fatal("a call that timed out against another server ended a native listener")
	default:
	}
	if entries, err := os.ReadDir(store.dir); err != nil || len(entries) != 0 {
		t.Fatalf("the private store holds %d file(s) (%v), want none", len(entries), err)
	}
}

// TestIdentifierCallErrorMarksOnlyATimeout holds identifierCallError to marking exactly the errors
// identifierTimedOut judges timeouts, whatever Go's wording of them.
func TestIdentifierCallErrorMarksOnlyATimeout(t *testing.T) {
	for _, c := range []struct {
		name   string
		err    error
		marked bool
	}{
		{"a client timeout", &url.Error{Op: "Get", URL: "http://127.0.0.1:1/v1/sessions", Err: context.DeadlineExceeded}, true},
		{"a refused connection", &url.Error{Op: "Get", URL: "http://127.0.0.1:1/v1/sessions", Err: syscall.ECONNREFUSED}, false},
		{"a canceled request", &url.Error{Op: "Get", URL: "http://127.0.0.1:1/v1/sessions", Err: context.Canceled}, false},
		{"a plain error", errors.New("unexpected EOF"), false},
	} {
		want := c.err.Error()
		if c.marked {
			want = identifierTimeoutMarker + want
		}
		if got := identifierCallError(c.err); got != want {
			t.Errorf("%s: %q, want %q", c.name, got, want)
		}
	}
}

// TestIdentifierListenerOutputScanFailsOnlyWhereHeld holds keepOutput to
// identifierListenerStderrHeld: an enforcement build's listener output holding a protected token is
// scanned, its findings counted on the scan's line, kept byte for byte in the private store, and
// fails exactly where the switch holds such a listener to the scan.
func TestIdentifierListenerOutputScanFailsOnlyWhereHeld(t *testing.T) {
	store, err := newIdentifierPrivateAnswerStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rig := &identifierSharedRig{}
	rig.protectTokens(identifierSideTokenPair{FieldID: "session_id", Left: "IDREFKEEPA", Right: "IDREFKEEPB"})
	l := &nativeListenerProcess{label: "H", enforcing: true, rig: rig, store: store}
	raw := `{"level":"WARN","msg":"session read","session_id":"IDREFKEEPA\rIDREFKEEPB"}` + "\n"
	var logged []string
	var kept string
	var keepErr error
	failures := identifierRunSoftly(t, func(tb testing.TB) {
		witness := &identifierFailureWitness{TB: tb, logged: func(msg string) { logged = append(logged, msg) }}
		kept, keepErr = l.keepOutput(witness, "listener-H", raw)
	})
	if (failures != 0) != identifierListenerStderrHeld {
		t.Fatalf("keepOutput failed %d check(s) with identifierListenerStderrHeld=%t", failures, identifierListenerStderrHeld)
	}
	if len(logged) != 1 || !strings.HasPrefix(logged[0], "scanned listener-H output: 2 lines ") || !strings.Contains(logged[0], " protected_token_pairs=1 ") || strings.HasSuffix(logged[0], " findings=0") {
		t.Fatalf("scan lines %q, want one counting the token's findings", logged)
	}
	if got, err := os.ReadFile(kept); keepErr != nil || err != nil || kept != filepath.Join(store.dir, "private-stderr-listener-H-1.log") || string(got) != raw {
		t.Fatalf("kept %q holding %q (%v, %v), want the output byte for byte in the private store", kept, got, keepErr, err)
	}
}

type githubProxyCall struct {
	Method     string `json:"method"`
	Path       string `json:"path"`
	BodySHA256 string `json:"body_sha256"`
	Status     int    `json:"status"`

	Request *identifierCapturedRequest `json:"-"`
	// Answered is the token a mint's answer carried (identifierInstallationMint), which a
	// comparison holds each call carrying a token to (identifierOrderConcurrent), and Expires the
	// expiry that answer carried, zero where it carried none the front could read.
	Answered string    `json:"-"`
	Expires  time.Time `json:"-"`
	// Granted is the installation a grant read's answer named (identifierInstallationGrant), which a
	// comparison holds a grant read it takes out of a mint race to (identifierGrantReadOwn), 0 where
	// the answer named none the front could read.
	Granted int64 `json:"-"`
	// Connection is how the call reached the front that logged it (r4ServeGitHubFront).
	Connection identifierCallConnection `json:"-"`
}

// identifierCallConnection is the connection a front read a call on: the client's address, the
// call's place among the requests the front read on that connection, 1 for the first, the time the
// front received it, and a digest of its method, target and Authorization, which a request the
// client's transport sends again repeats. Go's transport sends a request again only on a connection
// it reused (net/http persistConn.shouldRetryRequest), so a repeat on a later request of a
// connection is its transport's, not its caller's.
type identifierCallConnection struct {
	Remote   string
	Request  int64
	Received time.Time
	Digest   string
}

type brokerRelayCall struct {
	Method     string `json:"method"`
	Path       string `json:"path"`
	BodySHA256 string `json:"body_sha256"`
	Status     int    `json:"status"`

	Request *identifierCapturedRequest `json:"-"`
}

type identifierBrokerFront struct {
	server         *httptest.Server
	stub           *ciphertokentest.StubBroker
	introspections atomic.Int64
	relays         atomic.Int64
	mu             sync.Mutex
	handlers       map[string]http.HandlerFunc
	calls          []brokerRelayCall

	introspectionCalls []brokerRelayCall
	// lastIntrospection is when the front last answered an introspection: every Dispatch process
	// remembers a broker's answer for ciphertoken.AffirmativeCacheTTL from its answer.
	lastIntrospection time.Time
	// lastMetadata is when the front last relayed the broker's metadata document with 200, which
	// every Dispatch process answers from for identifierBrokerMetadataTTL from its read.
	lastMetadata time.Time
}

// identifierBrokerMetadataPath is the broker's RFC 8414 metadata document, which Dispatch reads to
// learn what the broker serves (internal/dispatch/cipher's metadataPath).
const identifierBrokerMetadataPath = "/.well-known/oauth-authorization-server"

// identifierBrokerMetadataTTL is how long a Dispatch process answers from one read of the broker's
// metadata (internal/dispatch/cipher's metadataTTL, the same five seconds in W's build).
const identifierBrokerMetadataTTL = 5 * time.Second

// identifierBrokerCacheWait is how long a capture opening at now waits for every Dispatch process
// to have let go of each broker answer it can still hold, so each stack asks the broker itself
// inside its own window wherever its request reads one: the introspection the front last answered,
// for a request that presents a broker token (identifierPresentsBrokerToken), and for every request
// the metadata document it last relayed. Each cache counts from Dispatch's own clock reading once
// the answer arrives, a moment after the front wrote it.
func identifierBrokerCacheWait(now, lastIntrospection, lastMetadata time.Time, introspects bool) time.Duration {
	const margin = 250 * time.Millisecond
	until := lastMetadata.Add(identifierBrokerMetadataTTL + margin)
	if introspected := lastIntrospection.Add(ciphertoken.AffirmativeCacheTTL + margin); introspects && introspected.After(until) {
		until = introspected
	}
	return max(until.Sub(now), 0)
}

// awaitAnswerCaches waits out identifierBrokerCacheWait for a request that introspects or not, and
// answers the shared wait's give-up (testwait.InHelper) where the test binary's deadline comes
// first.
func (bf *identifierBrokerFront) awaitAnswerCaches(introspects bool) error {
	bf.mu.Lock()
	lastIntrospection, lastMetadata := bf.lastIntrospection, bf.lastMetadata
	bf.mu.Unlock()
	return testwait.InHelper("awaitAnswerCaches", "every Dispatch process to let go of the broker answers it can still hold", func() bool {
		return identifierBrokerCacheWait(time.Now(), lastIntrospection, lastMetadata, introspects) == 0
	})
}

// identifierPresentsBrokerToken reports whether req presents a broker token, which Dispatch
// introspects unless it holds the broker's answer: by its credential, or by the DPoP proof of a
// token of its own (an approval form's), which sendBuiltWitnessed signs again.
func identifierPresentsBrokerToken(req identifierBuiltRequest) bool {
	return req.Credential == credBrokerPerson || req.Headers.Get("DPoP") != ""
}

// identifierPresentedBrokerToken is the broker token req goes with, as sendBuiltWitnessed sets its
// Authorization: the one a DPoP Authorization of its own headers names (an approval form's), else
// its fresh token, else rigToken, the rig's, for a broker credential; "" where req presents none,
// as with an Authorization of another scheme.
func identifierPresentedBrokerToken(req identifierBuiltRequest, rigToken string) string {
	if auth := req.Headers.Get("Authorization"); auth != "" {
		if token, ok := strings.CutPrefix(auth, "DPoP "); ok {
			return token
		}
		return ""
	}
	if req.FreshBrokerToken != "" {
		return req.FreshBrokerToken
	}
	if req.Credential == credBrokerPerson {
		return rigToken
	}
	return ""
}

// identifierFreshBrokerAnswer is nil where the window of delta, a request's capture, holds the
// broker's introspection of token, the fresh broker token the request presented: Dispatch, the
// front's one caller, then asked the broker itself (ciphertoken/introspect.go sends the token as
// the form's token field). Without it, the request was answered from a cache entry an earlier
// window filled.
func identifierFreshBrokerAnswer(delta *identifierRequestEffectDelta, token string) error {
	calls := delta.Calls["broker-introspection"]
	for _, call := range calls {
		payload, _ := call["payload"].(map[string]any)
		raw, _ := identifierEffectBytes(payload["raw"])
		if form, err := url.ParseQuery(string(raw)); err == nil && form.Get("token") == token {
			return nil
		}
	}
	return fmt.Errorf("its broker answer came from a cache entry a prior window filled: its window holds no introspection of its own broker token %s (%d introspection(s) of other tokens)", token, len(calls))
}

// identifierOwnRequestTablesOf is each table of identifierOwnRequestTables that req's own credential
// writes: the proof a broker token presents spends a dpop_proofs row, and its verification ties the
// session it proves to the person it names, once, in session_owners (identifierSessionTieChanges),
// which the B-to-H comparison then compares; a personal token stamps its last use on its own row
// (agent_tokens, or agent_read_tokens for a read token). A cookie's sign-in refresh of people is
// left out: it happens where each side's own confirmation has lapsed, so the guard judges it on each
// side alone (identifierJudgedViolations).
func identifierOwnRequestTablesOf(req identifierBuiltRequest) []string {
	var tables []string
	if identifierPresentsBrokerToken(req) {
		tables = append(tables, "dpop_proofs", "session_owners")
	}
	switch req.Credential {
	case credPersonalPerson, credPersonalSettings:
		tables = append(tables, "agent_tokens")
	case credPersonalRead:
		tables = append(tables, "agent_read_tokens")
	}
	return tables
}

// identifierWToBEventTables is, by event type, the tables a capture reads beside those the write
// changes: the thread's user_threads rows, the messages up to a message event's thread root, the
// ask's ask_followers rows, an ask event's ask with its project, and a project.updated's project
// rows of project_rank_orders and delivery_rank_project_revisions, which WB-34 binds W's rank_order
// and WB-17 B's rank_revision to. A comment event names an ask only where it is in an ask's thread,
// and no entry writes a comment there, so a comment type reads no asks.
var identifierWToBEventTables = map[string][]string{
	"comment.created":  {"user_threads", "ask_followers"},
	"comment.answered": {"user_threads"},
	"comment.resolved": {"ask_followers"},
	"comment.reopened": {"ask_followers"},
	"comment.edited":   {"ask_followers"},
	"comment.deleted":  {"ask_followers"},
	"ask.opened":       {"asks", "projects"},
	"ask.answered":     {"user_threads", "ask_followers", "asks", "projects"},
	"ask.edited":       {"ask_followers", "asks", "projects"},
	"ask.resolved":     {"ask_followers", "asks", "projects"},
	"ask.handed_back":  {"ask_followers", "asks", "projects"},
	"ask.asked_of":     {"asks", "projects"},
	"message.created":  {"messages", "user_threads"},
	"message.answered": {"messages", "user_threads"},
	"project.updated":  {"project_rank_orders", "delivery_rank_project_revisions"},
}

// identifierWToBCaptureTables is the tables of identifierWToBAfterTables a request of entry adds to
// its read list (ReadTables), since an effect snapshot holds a table's rows only where it reads
// that table and the compatibility list's builders bind the answer to rows the write read but did
// not change. On a route of WB-11a or WB-14a that is every one of them (a comment's mentions and
// deliveries, a document's reviews, versions and retirement). Elsewhere it is the tables of each
// event type the entry's effects name (identifierWToBEventTables), and all of them for an events
// effect that names no type, which may be any of them, an ask rewrite's ask.rewriting among them.
// POST /api/v2/comments/{id}/deliveries alone also reads comment_mentions.
func identifierWToBCaptureTables(entry identifierInventoryEntry) []string {
	route := identifierWToBRouteKey{entry.Method, entry.Pattern}
	if slices.Contains(identifierWB11aRoutes, route) || slices.Contains(identifierWB14aRoutes, route) {
		return identifierWToBAfterTables
	}
	var tables []string
	if route == (identifierWToBRouteKey{http.MethodPost, "/api/v2/comments/{id}/deliveries"}) {
		// WB-15 keys the delivery's wake by the mode the comment recorded on its mention
		// (wtobWB15DeliveryKey), which that mention's comment_mentions row alone holds; only the
		// comment's create writes the table (api/comment_create.go:780 at B), so the delivery
		// leaves it as read.
		tables = []string{"comment_mentions"}
	}
	for _, effect := range entry.Effects {
		if effect == "events" {
			return identifierWithTables(tables, []string{"messages", "user_threads", "ask_followers", "asks", "projects"})
		}
		if kind, ok := strings.CutPrefix(effect, "events:"); ok {
			tables = identifierWithTables(tables, identifierWToBEventTables[kind])
		}
	}
	return tables
}

// identifierWToBCapturingBuilders is a copy of builders in which each builder adds the tables
// identifierWToBCaptureTables names for its entry to each request's read list (ReadTables), so the
// capture reads them for the compatibility list's builders and compares only those the request's
// compared set names anyway.
func identifierWToBCapturingBuilders(builders map[string]registeredEntryBuilder) map[string]registeredEntryBuilder {
	out := make(map[string]registeredEntryBuilder, len(builders))
	for id, reg := range builders {
		build := reg.Builder
		reg.Builder = func(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
			req := build(t, env, entry, form)
			if tables := identifierWToBCaptureTables(entry); len(tables) > 0 {
				req.ReadTables = identifierWithTables(req.ReadTables, tables)
			}
			return req
		}
		out[id] = reg
	}
	return out
}

// TestIdentifierWToBCapturingBuildersReadTheAfterTables holds the tables a request reads for the
// compatibility list's builders, in its read list and never in its compared set: one on a route of
// WB-11a or WB-14a reads every table of identifierWToBAfterTables, one whose events effect names an
// event of person-inbox read (1) reads user_threads, and messages for a message event, one whose
// events effect names an ask event reads asks and projects for read (3), which one naming a comment
// event does not, one whose events effect names a project.updated reads the project's rank rows,
// one whose events effect names no type reads them all, each after the builder's own read tables
// and none twice; every request compares only the tables its builder names, any other request
// builds as it did, and the registry's own builders stay as they were.
func TestIdentifierWToBCapturingBuildersReadTheAfterTables(t *testing.T) {
	t.Parallel()
	building := func(req identifierBuiltRequest) identifierEntryBuilder {
		return func(*testing.T, *identifierCaseEnv, identifierInventoryEntry, string) identifierBuiltRequest {
			return req
		}
	}
	entries := map[string]identifierInventoryEntry{
		"accept":   {Method: http.MethodPost, Pattern: "/api/v1/comments/{id}/accept", Field: "actor.id", Effects: []string{"comments", "events", "request_keys"}},
		"restore":  {Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/restores", Field: "?session"},
		"comment":  {Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/comments", Field: "actor.id", Effects: []string{"comments", "events:comment.created", "request_keys"}},
		"answer":   {Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/answer", Field: "actor.id", Effects: []string{"events:ask.answered"}},
		"message":  {Method: http.MethodPost, Pattern: "/api/v2/agents/{session_id}/messages", Field: "path:session_id", Effects: []string{"events:message.created"}},
		"resolve":  {Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/resolve", Field: "actor.id", Effects: []string{"events:ask.resolved"}},
		"review":   {Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/reviews", Field: "actor.id", Effects: []string{"artifact_reviews", "events"}},
		"asked-of": {Method: http.MethodPut, Pattern: "/api/v1/asks/{id}/asked-of", Field: "?session", Effects: []string{"asks", "events:ask.asked_of"}},
		"settings": {Method: http.MethodPut, Pattern: "/api/v1/issues/{key}/settings", Field: "actor.id", Effects: []string{"issues", "events:issue.updated"}},
		"comment-delivery-v1": {Method: http.MethodPost, Pattern: "/api/v1/comments/{id}/deliveries", Field: "actor.id",
			Effects: []string{"comment_deliveries", "events:comment.delivery"}},
		"comment-delivery-v2": {Method: http.MethodPost, Pattern: "/api/v2/comments/{id}/deliveries", Field: "actor.id",
			Effects: []string{"comment_deliveries", "events:comment.delivery"}},
		"message-delivery-v2": {Method: http.MethodPost, Pattern: "/api/v2/messages/{id}/deliveries", Field: "actor.id",
			Effects: []string{"message_deliveries", "events:message.delivery"}},
		"project": {Method: http.MethodPut, Pattern: "/api/v1/projects/{key}/default-repository", Field: "actor.id", Effects: []string{"projects", "events:project.updated"}},
	}
	registered := map[string]registeredEntryBuilder{}
	own := map[string]identifierBuiltRequest{
		"accept":   {ExtraTables: []string{"comments", "doc_updates"}},
		"comment":  {ExtraTables: []string{"comments"}},
		"review":   {ExtraTables: []string{"artifact_reviews"}, ReadTables: []string{"user_threads"}},
		"asked-of": {ExtraTables: []string{"asks"}},
		"settings": {ExtraTables: []string{"issues"}},
	}
	for id, entry := range entries {
		registered[id] = registeredEntryBuilder{ID: id, Key: entry.key(), Builder: building(own[id])}
	}
	requestOf := func(builders map[string]registeredEntryBuilder, id string) identifierBuiltRequest {
		return builders[id].Builder(t, nil, entries[id], "ordinary")
	}
	capturing := identifierWToBCapturingBuilders(registered)
	if got, want := slices.Sorted(maps.Keys(capturing)), slices.Sorted(maps.Keys(registered)); !slices.Equal(got, want) {
		t.Fatalf("capturing builders = %v, want the registered %v", got, want)
	}
	for id, reg := range capturing {
		if reg.ID != registered[id].ID || reg.Key != registered[id].Key {
			t.Errorf("%s: registration became %s %+v, want %s %+v", id, reg.ID, reg.Key, registered[id].ID, registered[id].Key)
		}
	}
	for id, want := range map[string][]string{
		"accept":   identifierWToBAfterTables,
		"restore":  identifierWToBAfterTables,
		"comment":  {"user_threads", "ask_followers"},
		"answer":   {"user_threads", "ask_followers", "asks", "projects"},
		"message":  {"messages", "user_threads"},
		"resolve":  {"ask_followers", "asks", "projects"},
		"review":   {"user_threads", "messages", "ask_followers", "asks", "projects"},
		"asked-of": {"asks", "projects"},
		"settings": nil,
		// Only the v2 comment delivery reads its mention's row (wtobWB15DeliveryKey).
		"comment-delivery-v1": nil,
		"comment-delivery-v2": {"comment_mentions"},
		"message-delivery-v2": nil,
		"project":             {"project_rank_orders", "delivery_rank_project_revisions"},
	} {
		req := requestOf(capturing, id)
		if !slices.Equal(req.ReadTables, want) {
			t.Errorf("%s (%s %s, effects %v): the request reads %v, want %v", id, entries[id].Method, entries[id].Pattern, entries[id].Effects, req.ReadTables, want)
		}
		if !slices.Equal(req.ExtraTables, own[id].ExtraTables) {
			t.Errorf("%s: the request compares %v, want its builder's own %v", id, req.ExtraTables, own[id].ExtraTables)
		}
	}
	if got := requestOf(registered, "accept"); got.ReadTables != nil || !slices.Equal(got.ExtraTables, []string{"comments", "doc_updates"}) {
		t.Errorf("the registered builder itself now reads %v and compares %v, want no read list and [comments doc_updates]", got.ReadTables, got.ExtraTables)
	}
}

// TestIdentifierCaptureWaitsOutEachBrokerToken holds the capture start's broker settle: a request
// that presents a broker token, by its credential or by a DPoP proof of its own, waits until no
// Dispatch process holds the introspection the front last answered, a request that presents none
// does not, and every request waits until no process holds the metadata document the front last
// relayed.
func TestIdentifierCaptureWaitsOutEachBrokerToken(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	proof := http.Header{}
	proof.Set("Authorization", "DPoP idref-approve-token")
	proof.Set("DPoP", "idref-approve-proof")
	personal := http.Header{}
	personal.Set("Authorization", "Bearer dsp_idref-approve")
	for _, c := range []struct {
		name        string
		req         identifierBuiltRequest
		introspects bool
	}{
		{"broker credential", identifierBuiltRequest{Credential: credBrokerPerson}, true},
		{"unauthenticated with its own DPoP proof", identifierBuiltRequest{Credential: credUnauthenticated, Headers: proof}, true},
		{"unauthenticated with a personal token", identifierBuiltRequest{Credential: credUnauthenticated, Headers: personal}, false},
		{"personal credential", identifierBuiltRequest{Credential: credPersonalPerson}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := identifierPresentsBrokerToken(c.req); got != c.introspects {
				t.Fatalf("presents a broker token=%v, want %v", got, c.introspects)
			}
			want := time.Duration(0)
			if c.introspects {
				want = ciphertoken.AffirmativeCacheTTL + 250*time.Millisecond - time.Second
			}
			if got := identifierBrokerCacheWait(now, now.Add(-time.Second), time.Time{}, identifierPresentsBrokerToken(c.req)); got != want {
				t.Errorf("wait after an introspection a second ago=%s, want %s", got, want)
			}
		})
	}
	t.Run("metadata relayed a second ago", func(t *testing.T) {
		if got, want := identifierBrokerCacheWait(now, time.Time{}, now.Add(-time.Second), false), identifierBrokerMetadataTTL+250*time.Millisecond-time.Second; got != want {
			t.Errorf("wait=%s, want %s", got, want)
		}
	})
	t.Run("metadata relayed 34 seconds ago", func(t *testing.T) {
		if got := identifierBrokerCacheWait(now, time.Time{}, now.Add(-34*time.Second), true); got != 0 {
			t.Errorf("wait=%s, want none", got)
		}
	})
}

func startIdentifierBrokerFront(t *testing.T, stub *ciphertokentest.StubBroker) *identifierBrokerFront {
	t.Helper()
	target, err := url.Parse(stub.Server.URL)
	if err != nil {
		t.Fatalf("parse stub broker URL: %v", err)
	}
	rp := httputil.NewSingleHostReverseProxy(target)
	bf := &identifierBrokerFront{
		stub:     stub,
		handlers: map[string]http.HandlerFunc{},
	}
	bf.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := captureIdentifierHTTPRequest(r)
		if r.URL.Path == ciphertoken.IntrospectPath {
			bf.introspections.Add(1)
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			rp.ServeHTTP(rec, r)
			bf.mu.Lock()
			bf.lastIntrospection = time.Now()
			bf.introspectionCalls = append(bf.introspectionCalls, brokerRelayCall{
				Method: r.Method, Path: r.URL.Path, BodySHA256: request.BodySHA256, Status: rec.status, Request: identifierEffectRequest(request),
			})
			bf.mu.Unlock()
			return
		}
		bf.relays.Add(1)
		bf.mu.Lock()
		handler := bf.handlers[r.Method+" "+r.URL.Path]
		bf.mu.Unlock()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		if handler != nil {
			handler(rec, r)
		} else {
			rec.Header().Set("Content-Type", "application/json")
			rec.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(rec, `{"code":"NOT_FOUND","error":"no broker relay fixture registered"}`)
		}
		bf.mu.Lock()
		if r.Method == http.MethodGet && r.URL.Path == identifierBrokerMetadataPath && rec.status == http.StatusOK {
			bf.lastMetadata = time.Now()
		}
		bf.calls = append(bf.calls, brokerRelayCall{
			Method:     r.Method,
			Path:       r.URL.Path,
			BodySHA256: request.BodySHA256,
			Status:     rec.status,
			Request:    identifierEffectRequest(request),
		})
		bf.mu.Unlock()
	}))
	t.Cleanup(bf.server.Close)
	return bf
}

func (bf *identifierBrokerFront) URL() string { return bf.server.URL }

func (bf *identifierBrokerFront) RegisterRelay(method, path string, handler http.HandlerFunc) {
	bf.mu.Lock()
	defer bf.mu.Unlock()
	key := strings.ToUpper(method) + " " + path
	if handler == nil {
		delete(bf.handlers, key)
		return
	}
	bf.handlers[key] = handler
}

func (bf *identifierBrokerFront) RelayCount() int64 { return bf.relays.Load() }

func (bf *identifierBrokerFront) IntrospectionCount() int64 { return bf.introspections.Load() }

func (bf *identifierBrokerFront) RelayCalls() []brokerRelayCall {
	bf.mu.Lock()
	defer bf.mu.Unlock()
	return slices.Clone(bf.calls)
}

type identifierExternalProbes struct {
	ListenerProxy *identifierListenerProxy
	// ListenerURL is where Dispatch calls its listener when a front stands before ListenerProxy (a
	// prepared stack's hook, r4PreparedStartHookProxy); the front forwards each call with the Host
	// Dispatch sent, so the proxy logs the front's host. Empty where Dispatch calls the proxy itself.
	ListenerURL      string
	ListenerNATS     *identifierNATSProxy
	Broker           *ciphertokentest.StubBroker
	BrokerFront      *identifierBrokerFront
	GitHubURL        string
	GitHubRequests   *atomic.Int64
	githubMu         sync.Mutex
	githubCalls      []githubProxyCall
	AgentStreamStops *atomic.Int64
	BlobStore        *filestest.S3
	BlobProxy        *identifierListenerProxy
	BlobBucket       string
	NATSConn         *natsgo.Conn
	NATSJetStream    natsgo.JetStreamContext
	ListenerDurable  string

	agentStreamMu     sync.Mutex
	agentStreamFrames []map[string]any
	AgentRelay        *identifierAgentRelay

	// GitHubFrontCloses has the R4 GitHub front answer each call with Connection: close
	// (r4ServeGitHubFront), so the process's transport, which sends a request again only on a
	// connection it reused, keeps none on which to send a call whose connection the stand-in dropped.
	GitHubFrontCloses bool
}

func (p *identifierExternalProbes) GitHubCalls() []githubProxyCall {
	p.githubMu.Lock()
	defer p.githubMu.Unlock()
	return slices.Clone(p.githubCalls)
}

func (p *identifierExternalProbes) recordGitHubCall(c githubProxyCall) {
	p.githubMu.Lock()
	defer p.githubMu.Unlock()
	p.githubCalls = append(p.githubCalls, c)
}

// recordAgentStreamFrame keeps msg, a frame Dispatch sent on an agent's control subject that one
// of the stack's responders took, in the agent-stream call log, and counts it among the stack's
// stops. A responder records the frame before it answers, so the frame is kept by the time
// Dispatch's answer to the request that sent it comes.
func (p *identifierExternalProbes) recordAgentStreamFrame(msg *natsgo.Msg) {
	p.agentStreamMu.Lock()
	defer p.agentStreamMu.Unlock()
	p.agentStreamFrames = append(p.agentStreamFrames, map[string]any{
		"subject": msg.Subject, "headers": identifierEffectHeaders(msg.Header), "data": identifierEffectPayload(msg.Data),
	})
	p.AgentStreamStops.Add(1)
}

// captureEffectSnapshot reads a snapshot of the compared set on pool, and moves the stack serving
// pool among its windows (identifierWindowState): the snapshot after an opener (openWindow) opens a
// window, failing t where no hold of the suggestion outcome sweep is taken on the database then,
// and the next one closes it, logs its span (logWindowSpan), releases the hold its opener took and
// fails t naming each pass of a sweep no window may start inside (identifierWindowSweeps) that
// started from the window's readying to its close (identifierSweepsStartedIn): the held lease keeps
// the compaction sweep's out (identifierIdleDuties), and the day's interval the maintenance sweep's
// (identifierQuietBackground).
// A snapshot no opener readied fails t.
func captureEffectSnapshot(t *testing.T, ctx context.Context, pool *pgxpool.Pool, probes *identifierExternalProbes, extraTables []string) identifierEffectSnapshot {
	t.Helper()
	identifierInventoryPhase(t, "snapshot")
	s := identifierStackOfPool(pool)
	held := s != nil && identifierSweepHeld(s.DatabaseURL)
	if s != nil && !held {
		s.windowMu.Lock()
		took, err := s.window.holdFor(held, func(label string) (*identifierSweepHold, error) {
			return identifierTakeSweepHold(t, s.DatabaseURL, label)
		}, time.Now)
		s.windowMu.Unlock()
		if err != nil {
			t.Fatalf("%s %s: take the hold of the suggestion outcome sweep: %v", s.Role, t.Name(), err)
		}
		held = took
	}
	snap, err := captureEffectSnapshotResult(identifierAgentRelayCaseContext(ctx, t), pool, probes, extraTables, false)
	if err != nil {
		t.Fatal(err)
	}
	if s != nil {
		s.windowMu.Lock()
		span, hold, err := s.window.snapshot(snap.At, held)
		s.windowMu.Unlock()
		if err != nil {
			t.Fatalf("%s %s: %v", s.Role, t.Name(), err)
		}
		if span != nil {
			s.logWindowSpan(t, *span)
			identifierReleaseSweepHold(t, hold)
			for _, sweep := range identifierSweepsStartedIn(identifierSweepPassesOn(s.DatabaseURL), identifierTimeWindow{Start: snap.At.Add(-span.span), End: time.Now()}) {
				t.Errorf("%s %s: %s", s.Role, span.label, sweep)
			}
		}
	}
	return snap
}

// captureEffectSnapshotResult is captureEffectTables, with readTables read beside extraTables and
// not compared, and then what the probes recorded (readEffectFronts). Inventory collection returns
// errors instead of changing the caller's test verdict.
func captureEffectSnapshotResult(ctx context.Context, pool *pgxpool.Pool, probes *identifierExternalProbes, extraTables []string, calls bool, readTables ...string) (identifierEffectSnapshot, error) {
	snap, err := captureEffectTables(ctx, pool, extraTables, readTables)
	if err != nil {
		return identifierEffectSnapshot{}, err
	}
	if err := readEffectFronts(ctx, &snap, probes, calls); err != nil {
		return identifierEffectSnapshot{}, err
	}
	return snap, nil
}

// readEffectFronts puts on snap, whose Probes it fills, the probes' counters and, where calls,
// their call logs and the notification stream's messages. It reads no table.
func readEffectFronts(ctx context.Context, snap *identifierEffectSnapshot, probes *identifierExternalProbes, calls bool) error {
	if probes != nil {
		if probes.ListenerProxy != nil {
			snap.Probes["listener_requests"] = probes.ListenerProxy.totalRequests.Load()
			snap.Probes["listener_sends"] = probes.ListenerProxy.sendRequests.Load()
		}
		if probes.BrokerFront != nil {
			snap.Probes["broker_relays"] = probes.BrokerFront.RelayCount()
		}
		if probes.GitHubRequests != nil {
			calls := probes.GitHubCalls()
			snap.Probes["github_requests"] = probes.GitHubRequests.Load()
			for _, call := range calls {
				snap.GitHubCalls = append(snap.GitHubCalls, identifierSnapshotGitHubCall{Method: call.Method, Path: call.Path, Status: call.Status})
			}
		}
		if probes.AgentStreamStops != nil {
			snap.Probes["agent_stream_stops"] = probes.AgentStreamStops.Load()
		}
		if probes.AgentRelay != nil {
			if err := probes.AgentRelay.probe(ctx, snap.Probes); err != nil {
				return err
			}
		}
		if probes.BlobStore != nil {
			snap.Probes["blob_writes"] = int64(len(probes.BlobStore.Requests()))
		}
		if probes.NATSJetStream != nil {
			info, err := probes.NATSJetStream.StreamInfo(bus.Stream, natsgo.Context(ctx))
			if err != nil && !errors.Is(err, natsgo.ErrStreamNotFound) {
				return fmt.Errorf("read the notification stream: %w", err)
			}
			if info != nil {
				snap.Probes["nats_stream_head"] = int64(info.State.LastSeq)
			} else {
				snap.Probes["nats_stream_head"] = 0
			}
			snap.StreamName = bus.Stream
			snap.StreamSubjectAt = func(seq uint64) (string, error) {
				msg, err := probes.NATSJetStream.GetMsg(bus.Stream, seq)
				if err != nil {
					return "", err
				}
				return msg.Subject, nil
			}
			if calls {
				snap.StreamMessageAt = func(seq uint64) (map[string]any, error) {
					msg, err := probes.NATSJetStream.GetMsg(bus.Stream, seq, natsgo.Context(ctx))
					if err != nil {
						return nil, err
					}
					return map[string]any{
						"stream": bus.Stream, "sequence": json.Number(strconv.FormatUint(msg.Sequence, 10)),
						"stored_at": msg.Time.UTC().Format(time.RFC3339Nano), "subject": msg.Subject,
						"headers": identifierEffectHeaders(msg.Header), "data": identifierEffectPayload(msg.Data),
					}, nil
				}
			}
		}
	}
	if calls {
		snap.Calls = captureIdentifierProbeCalls(probes)
		snap.Minted = captureIdentifierMintedTokens(probes)
	}
	return nil
}

func assertEffectSnapshotEqual(t *testing.T, label string, before, after identifierEffectSnapshot) {
	t.Helper()
	diffs := identifierSnapshotTableDiffs(before, after, nil)
	diffs = append(diffs, identifierSnapshotProbeDiffs(before, after, nil)...)
	diffs = append(diffs, identifierEventHorizonRefusal(before, after)...)
	if len(diffs) > 0 {
		t.Errorf("%s: refusal caused unexpected side effects:\n  %s", label, strings.Join(diffs, "\n  "))
	}
}

type identifierSharedRig struct {
	pool              *x509.CertPool
	caPEM             []byte
	serving           tls.Certificate
	broker            *ciphertokentest.StubBroker
	brokerFront       *identifierBrokerFront
	brokerAccountFile string
	agentCaller       *ciphertokentest.Caller
	brokerPersonToken string
	// brokerAnswer is the broker's introspection of brokerPersonToken, which every token
	// freshBrokerPersonToken mints is answered with too.
	brokerAnswer      ciphertoken.Introspection
	issuerURL         string
	clientID          string
	clientSecret      string
	listenerTokenFile string
	signingKey        string
	githubPEM         string
	githubKey         *rsa.PrivateKey
	dutyMu            sync.Mutex
	dutyHolders       map[string]*identifierDutyHolder
	// fillHeld is each database whose stacks hold identifierFillDuty from before their process
	// launches (holdFillOn, holdFillBeforeLaunch); dutyMu guards it.
	fillHeld map[string]bool
	// protected is the side tokens of every lone-CR identifier the run sent or seeded
	// (protectTokens), which each enforcement build's stop scans its whole stderr for.
	protectedMu   sync.Mutex
	protected     []identifierSideTokenPair
	protectedSeen map[[2]string]bool
	// seedLines is each seeding write's access line the stop scan of the stack it ran on sets aside
	// for the tokens of the id it seeded (setAsideSeedLine).
	seedLines []identifierSeedLine
	// loneCRSends is each request the shared send path sent with a lone CR in an identifier and no
	// side token (noteLoneCRSend), which the run's check holds to a protected or scanned token
	// (loneCRSendFindings).
	loneCRSends []identifierLoneCRSend
	// inventory is the identifier inventory's entries by ID, whose routes name the identifier slots
	// of a sent request (identifierSentLoneCRValues).
	inventory map[string]identifierInventoryEntry
	// nextUserAgent is the harness's identifierRefusalsHarness.nextUserAgent, for a sender that
	// holds a stack and not the harness (identifierRoleStack.nextUserAgent).
	nextUserAgent func(prefix string) string
}

// freshBrokerPersonToken is the broker token named name, which the stub broker answers as it
// answers brokerPersonToken. Every call with one name answers the same token, so the stacks of one
// comparison present one token: Dispatch keeps a broker's answer in each process alone, keyed by
// the token (ciphertoken's Verifier.known), so each process meets it new in its own window.
func (rig *identifierSharedRig) freshBrokerPersonToken(name string) string {
	token := rig.brokerPersonToken + "-" + name
	identifierBrokerSays(rig.broker, token, rig.brokerAnswer)
	return token
}

// presentFreshBrokerToken gives req, a captured request of entry id's form, the broker token that
// form presents on every build: W's at warning-build, and B's and H's at refusal-build, which each
// compare with W's stored answer. A request whose builder signs a broker token of its own in its
// headers (an approval form's, a daemon's) keeps that token and the capture's wait.
func (h *identifierRefusalsHarness) presentFreshBrokerToken(req *identifierBuiltRequest, id, form string) {
	if req.inventoryEffects != nil && req.Credential == credBrokerPerson && req.Headers.Get("DPoP") == "" {
		req.FreshBrokerToken = h.Rig.freshBrokerPersonToken("entry-" + id + "-" + form)
	}
}

type identifierDutyHolder struct {
	conn  *pgx.Conn
	users int
	// held is the idle duties the holder holds: identifierIdleDuties but those the stacks of its
	// database drive.
	held []string
	// fill is whether it holds identifierFillDuty, taken before a process launched on its database
	// (holdFillBeforeLaunch).
	fill bool
}

// identifierFillDuty is the lease of the display tree fill (texttreefill.Run, fillLease,
// texttreefill.go:70-71 at B d00d0711, :68-69 at W 6cece6d2), a pass that serves one aligned hour
// and ticks first as its process starts (texttreefill.go:386-389, duty.TickAtStart). A tick runs
// where its database's duty_passes holds no pass of that hour (the constants readPeriod and
// recordPass, duty/exclusive.go:172-180 at B, docs at :100-103 and :167-171), and a copy carries its
// source's record, so a process that starts in a later hour than those of the database it was copied
// from fills that copy alone: whether one side of a comparison holds display trees the other lacks
// would then depend on the clock. So the upgraded database, in every run, from after W's seeding
// (holdUpgradedFill), and each database the mixed-build family creates, from before any process
// launches there, hold it (holdFillOn), and a stop on such a database fails where its processes ran
// a pass of it; R4's and the recovery exercise's databases leave it to run.
const identifierFillDuty = "text-tree-fill"

// holdFillOn marks databaseURL as a database whose stacks hold identifierFillDuty from before
// their process launches (holdFillBeforeLaunch).
func (r *identifierSharedRig) holdFillOn(databaseURL string) {
	r.dutyMu.Lock()
	defer r.dutyMu.Unlock()
	if r.fillHeld == nil {
		r.fillHeld = map[string]bool{}
	}
	r.fillHeld[databaseURL] = true
}

// holdsFill reports whether databaseURL is marked to hold identifierFillDuty (holdFillOn).
func (r *identifierSharedRig) holdsFill(databaseURL string) bool {
	if r == nil {
		return false
	}
	r.dutyMu.Lock()
	defer r.dutyMu.Unlock()
	return r.fillHeld[databaseURL]
}

// identifierFillPassRefusal names role, a stack whose database holds the fill, by the first line of
// output, its processes' log, that records a display tree fill pass as run (duty.Exclusive's
// "leased pass ran" line of identifierFillDuty); nil where no line does.
func identifierFillPassRefusal(role, output string) error {
	for line := range strings.Lines(output) {
		fields := parseSlogTextLine(line)
		if fields["msg"] == "dispatch duty: leased pass ran" && fields["lease"] == identifierFillDuty {
			return fmt.Errorf("stack %s ran a display tree fill pass on a database that holds the fill: %s", role, strings.TrimSpace(line))
		}
	}
	return nil
}

// holdFillBeforeLaunch takes identifierFillDuty on the duty holder of s's database where the rig
// marks it (holdFillOn), before s's process launches, so the display tree fill's first tick at
// start is skipped whatever the hour. The holder it opens has no user until s holds its idle duties
// on it (holdIdleDuties), whose last release closes it; one no stack came to use closes as t ends.
func (s *identifierRoleStack) holdFillBeforeLaunch(t *testing.T) {
	t.Helper()
	s.Rig.dutyMu.Lock()
	defer s.Rig.dutyMu.Unlock()
	if !s.Rig.fillHeld[s.DatabaseURL] {
		return
	}
	if s.Rig.dutyHolders == nil {
		s.Rig.dutyHolders = map[string]*identifierDutyHolder{}
	}
	holder := s.Rig.dutyHolders[s.DatabaseURL]
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if holder == nil {
		conn, err := pgx.Connect(ctx, s.DatabaseURL)
		if err != nil {
			t.Fatalf("%s open the duty lease holder before launch: %v", s.Role, err)
		}
		holder = &identifierDutyHolder{conn: conn}
		s.Rig.dutyHolders[s.DatabaseURL] = holder
		url := s.DatabaseURL
		t.Cleanup(func() {
			s.Rig.dutyMu.Lock()
			defer s.Rig.dutyMu.Unlock()
			if holder.users == 0 && s.Rig.dutyHolders[url] == holder {
				_ = holder.conn.Close(context.Background())
				delete(s.Rig.dutyHolders, url)
			}
		})
	}
	if holder.fill {
		return
	}
	if _, err := holder.conn.Exec(ctx, `SELECT pg_advisory_lock($1, hashtext($2))`, int32(0x4C4F4F50), identifierFillDuty); err != nil {
		t.Fatalf("%s hold duty %s before launch: %v", s.Role, identifierFillDuty, err)
	}
	holder.fill = true
	t.Logf("role %s holds duty %s from before its launch: holder_backend_pid=%d", s.Role, identifierFillDuty, holder.conn.PgConn().PID())
}

// launchHoldingFill takes identifierFillDuty where s's database holds it (holdFillBeforeLaunch),
// then starts s's process with start: the fill's first tick runs as the process starts, so a hold
// taken after start would come after the pass it is to refuse.
func (s *identifierRoleStack) launchHoldingFill(t *testing.T, start func() *dispatchProcess) *dispatchProcess {
	t.Helper()
	s.holdFillBeforeLaunch(t)
	return start()
}

// fillHeld reports whether s's database is one whose stacks hold identifierFillDuty (holdFillOn)
// and its duty holder holds it.
func (s *identifierRoleStack) fillHeld() bool {
	s.Rig.dutyMu.Lock()
	defer s.Rig.dutyMu.Unlock()
	holder := s.Rig.dutyHolders[s.DatabaseURL]
	return s.Rig.fillHeld[s.DatabaseURL] && holder != nil && holder.fill
}

// identifierIdleDuties are the leases of the background passes no window of a stack may meet: a
// stack holds each (holdIdleDuties), but those of the passes its case drives itself. duty.Exclusive
// takes a lease with pg_try_advisory_lock, so a pass whose lease the stack holds is skipped. W has
// no hnsw-freeze timer, so on its databases that hold keeps nothing from running.
var identifierIdleDuties = []string{"architecture-import", "delivery-reconcile", "ci-reconcile", "webhook-redelivery", "settlement-resumption", "block-index", "refs-forms-result", "search-term-stats", "document-compaction", "hnsw-freeze"}

// identifierIdleDutiesBut is identifierIdleDuties less driven, the leases of the passes a stack's
// case drives. A driven name that is no idle duty is refused: the stack would then hold the lease of
// the pass its case means to run.
func identifierIdleDutiesBut(driven []string) ([]string, error) {
	for _, duty := range driven {
		if !slices.Contains(identifierIdleDuties, duty) {
			return nil, fmt.Errorf("%q is no idle duty", duty)
		}
	}
	return slices.DeleteFunc(slices.Clone(identifierIdleDuties), func(duty string) bool { return slices.Contains(driven, duty) }), nil
}

// identifierQuietBackground is the schedule a stack whose windows a case compares runs its
// background work on: no timed pass comes due within a case and none runs at start, a process
// stamps its heartbeat rarely (identifierProcessHeartbeat), and a document's edit notice waits a
// day. A case that drives a pass sets that pass's own schedule over it.
func identifierQuietBackground() map[string]string {
	return map[string]string{
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL":        "24h",
		"DISPATCH_TEST_CI_RECONCILE_AT_START":        "0",
		"DISPATCH_TEST_REDELIVERY_INTERVAL":          "24h",
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL":  "24h",
		"DISPATCH_TEST_RECONCILE_AT_START":           "0",
		"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "0",
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL":   "24h",
		"DISPATCH_TEST_EDIT_NOTICE_QUIET":            "24h",
		"DISPATCH_TEST_PROCESS_HEARTBEAT":            identifierProcessHeartbeat.String(),
	}
}

func newIdentifierSharedRig(t *testing.T, issuerBin string) *identifierSharedRig {
	t.Helper()
	authority, err := proxyrulestest.NewAuthority("identifier-refusals e2e CA")
	if err != nil {
		t.Fatalf("create CA: %v", err)
	}
	leaf, _, err := authority.Leaf([]string{idRefCanonicalHost})
	if err != nil {
		t.Fatalf("create leaf cert: %v", err)
	}
	secretBytes := make([]byte, 16)
	if _, err := rand.Read(secretBytes); err != nil {
		t.Fatal(err)
	}
	clientID := "dispatch-idref-canonical"
	clientSecret := hex.EncodeToString(secretBytes)

	dir := t.TempDir()
	secretFile := filepath.Join(dir, "client.secret")
	if err := os.WriteFile(secretFile, []byte(clientSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	listenerTokenFile := filepath.Join(dir, "dispatch-listener.token")

	if issuerBin == "" {
		issuerBin = cmdtest.BuildCommand(t, cmdtest.Command{Name: "dev-oidc-issuer", Dir: "../dev-oidc-issuer"})
	}
	cmd := exec.Command(issuerBin,
		"--code-flow", clientID+"="+secretFile+"="+idRefCanonicalOrigin+"/auth/callback",
		"--sign-in-as", idRefPersonEmail,
		"--sign-in-group", idRefPersonGroup,
		"--token", idRefListenerAudience+"="+idRefDispatchPrincipal+"="+listenerTokenFile,
	)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH")}
	issuerProc := cmdtest.Start(t, "dev-oidc-issuer", cmd)
	issuerProc.WaitForOutput(t, "issuer listening url=")
	m := e2eIssuerListening.FindStringSubmatch(issuerProc.Output.String())
	if m == nil {
		t.Fatalf("dev-oidc-issuer printed no listening URL:\n%s", issuerProc.Output.String())
	}
	// Wait until dev-oidc-issuer has written Dispatch's listener identity token file.
	testwait.Until(t, "dev-oidc-issuer to populate listener token file "+listenerTokenFile, func() (string, bool) {
		info, err := os.Stat(listenerTokenFile)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d bytes", info.Size()), info.Size() > 0
	})

	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	brokerToken := "idref-broker-person-token"
	brokerAnswer := ciphertoken.Introspection{
		Active:       true,
		Session:      idRefBrokerSession,
		Person:       idRefPersonEmail,
		ProjectScope: ciphertoken.ProjectScopePerson,
		Scope:        "dispatch.write",
		ExpiresAt:    time.Now().Add(2 * time.Hour).Unix(),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   caller.JKT(),
	}
	identifierBrokerSays(broker, brokerToken, brokerAnswer)
	githubKey, githubPEM := githubtest.Key(t)

	return &identifierSharedRig{
		pool:              authority.Pool(),
		caPEM:             authority.CertificatePEM(),
		serving:           *leaf,
		broker:            broker,
		brokerFront:       startIdentifierBrokerFront(t, broker),
		brokerAccountFile: writeFile(t, "idref-broker-account-token", "idref-dispatch-broker-account\n"),
		agentCaller:       caller,
		brokerPersonToken: brokerToken,
		brokerAnswer:      brokerAnswer,
		issuerURL:         m[1],
		clientID:          clientID,
		clientSecret:      clientSecret,
		listenerTokenFile: listenerTokenFile,
		signingKey:        multiprocessSigningKey,
		githubPEM:         githubPEM,
		githubKey:         githubKey,
	}
}

type identifierCredentials struct {
	PersonCookie          *http.Cookie
	PersonalPersonToken   string
	PersonalReadToken     string
	PersonalSettingsToken string
}

type identifierRoleStack struct {
	Role        string
	Input       identifierRoleInput
	Rig         *identifierSharedRig
	DatabaseURL string
	Pool        *pgxpool.Pool
	NATSServer  *testnats.Server
	NATSURL     string
	Listener    *nativeListenerProcess
	Probes      *identifierExternalProbes
	Process     *dispatchProcess
	// servingOutput, on a stack with no Process of its own (the recovery exercise's database
	// stack), is each line holding text that the Dispatch process serving its database has logged
	// (servingLines), and servingAPI how a settle reaches that process (noteCompaction).
	servingOutput      func(text string) (string, error)
	servingAPI         identifierServingAPI
	BinarySHA          string
	Health             dispatchHealthzSnapshot
	ClockAlignment     *identifierProcessAlignment
	FrontDoor          string
	HTTPClient         *http.Client
	DirectHTTP         *http.Client
	Creds              identifierCredentials
	natsDisabled       bool
	listenerSessionsMu sync.Mutex
	listenerSessions   identifierListenerRegistrations
	// fixtureRenewedAt is when renewFixtureSessions last finished, lastSentAt when
	// sendBuiltWitnessed last sent a request, and identitySent, by credential the identity cache
	// keeps, the request of its that last presented it, ended at lastSentAt; listenerSessionsMu
	// guards all three.
	fixtureRenewedAt time.Time
	lastSentAt       time.Time
	identitySent     map[identifierCredentialKind]identifierIdentityUse
	// identityUsesMu guards identityUses and identityUsesFrom: identityUses is, by credential the
	// identity cache keeps, the last request the access log of the process whose output
	// identityUsesFrom is shows presenting it, whichever path sent it (observeIdentityUses).
	identityUsesMu     sync.Mutex
	identityUses       map[identifierCredentialKind]identifierIdentityUse
	identityUsesFrom   *cmdtest.LockedBuffer
	stopped            bool
	startupDur         time.Duration
	dutyLeaseConn      *pgx.Conn
	githubWindowStart  time.Time
	listenerReadyMu    sync.Mutex
	listenerReadyCount int
	listenerReadyAt    time.Time
	// rewriteRuns are the ask rewrite runs whose end a case saw (recordRewriteRun);
	// rewriteRunsMu guards them.
	rewriteRunsMu sync.Mutex
	rewriteRuns   []identifierRewriteRun
	// readyExposure is how long the stack's last R4 window lay open to its listener's
	// listener_ready reports, from its settle's last reading of the next one's due time to the
	// window's count of them, and readyExposureWindow that window's label (r4ListenerReadyLead);
	// listenerReadyMu guards both.
	readyExposure       time.Duration
	readyExposureWindow string
	// passes are the witnessed reconcile passes launched on the stack, settled at stop while its
	// pool is open (identifierPassRecord.settle).
	passes []*identifierPassRecord
	// The gone horizon and reaper interval the stack's listener logged at its start, zero until
	// awaitSessionReaps first reads them.
	sessionWindowsMu sync.Mutex
	sessionWindows   identifierSessionWindows
	// exchanges are the reads each request's exchange hook made on the stack, by the hook's key
	// (exchangeReads).
	exchangeMu sync.Mutex
	exchanges  map[string]identifierExchangeReads
	// relaunched are the stack's earlier Dispatch processes that a relaunch replaced (an R4 stack's
	// restart, the legacy W seeding's change of App), whose stderr its stop scans beside the
	// current process's.
	relaunched []*dispatchProcess
	// dispatchEnv and dispatchNATS are the settings each Dispatch process of the stack starts with
	// (launch), the GitHub App's apart.
	dispatchEnv  map[string]string
	dispatchNATS string
	// window is where the stack stands among its probes' windows (identifierWindowState), which
	// windowMu guards.
	windowMu sync.Mutex
	window   identifierWindowState
	// startXact is the database's transaction snapshot, pg_current_snapshot(), as read before the
	// stack's process first migrated or wrote it: a row whose xmin committed before it was written by
	// what served the database earlier (famMiscPriorStateClass).
	startXact string
	// setupXacts and setupTime are the transactions and the time of the stack's own writes once it
	// serves: its sign-in, which writes the person's people row, its token mints, the seed project
	// and the listener sessions (famMiscWriterLog.setUp).
	setupXacts identifierXactWindow
	setupTime  identifierTimeWindow
	// compactionNotes are the documents a settle noted on the compaction queue of the stack's
	// serving process itself (compactionReading).
	compactionNotes identifierCompactionNotes
	// inFlight counts the requests the harness has sent the stack on HTTPClient or DirectHTTP whose
	// answer's body is not yet closed (identifierCountedTransport).
	inFlight *atomic.Int64
}

func startIdentifierRoleStack(t *testing.T, role string, input identifierRoleInput, rig *identifierSharedRig, databaseURL string) *identifierRoleStack {
	t.Helper()
	return startIdentifierRoleStackWith(t, role, input, rig, identifierStackOptions{DatabaseURL: databaseURL})
}

// identifierProcessHeartbeat is how often each stack's Dispatch process stamps its row in the
// registry of live server processes (server_processes.heartbeat_at), 5 s by default
// (processes.HeartbeatInterval), so that few case windows hold a beat; a beat that still lands in
// one is judged by the own-row rule (identifierOwnRowChanges). It stays well below
// processes.PruneAge, 10 minutes at W, B and H, past which the prune deletes a process's own row.
// identifierProcessHeartbeatSource is where each build reads the setting.
const (
	identifierProcessHeartbeat       = 5 * time.Minute
	identifierProcessHeartbeatSource = "DISPATCH_TEST_PROCESS_HEARTBEAT read at cmd/dispatch/boot_config_testing.go:36 at W 6cece6d2, :44 at B d00d0711 and at H, applied at startup_preflight.go:44-46 in each"
)

func startIdentifierRoleStackWith(t *testing.T, role string, input identifierRoleInput, rig *identifierSharedRig, opts identifierStackOptions) *identifierRoleStack {
	t.Helper()
	startPhase := opts.inventoryPhase
	if startPhase == "" {
		startPhase = "start"
	}
	identifierInventoryPhase(t, startPhase)
	t0 := time.Now()
	databaseURL := opts.DatabaseURL
	if databaseURL == "" {
		databaseURL = storetest.Empty(t)
	}
	natsSrv, natsURL := testnats.Start(t)
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	nc, err := natsgo.Connect(natsURL)
	if err != nil {
		t.Fatalf("%s connect NATS: %v", role, err)
	}
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatalf("%s jetstream: %v", role, err)
	}

	listenerNATS := newIdentifierNATSProxy(t, natsURL)
	listener := startNativeListenerProcess(t, role, input, listenerNATS.URL(), rig)
	listenerProxy := startIdentifierListenerProxy(t, listener.url(""))

	probes := &identifierExternalProbes{
		ListenerProxy:    listenerProxy,
		ListenerNATS:     listenerNATS,
		Broker:           rig.broker,
		BrokerFront:      rig.brokerFront,
		GitHubRequests:   new(atomic.Int64),
		AgentStreamStops: new(atomic.Int64),
		NATSConn:         nc,
		NATSJetStream:    js,
		ListenerDurable:  bus.ListenerDurable("idref-" + strings.ToLower(role)),
	}
	ghURL := startIdentifierGitHubStandIn(t, probes)
	probes.GitHubURL = ghURL
	// Every stack has a blob store of its own, so one bucket name serves them all, and the blob
	// calls of two stacks name one bucket in their paths.
	blobBucket := idRefBlobBucket
	blobStore := filestest.NewS3Server(t, blobBucket)
	probes.BlobStore = blobStore
	probes.BlobBucket = blobBucket
	s3Endpoint := *blobStore.Config().BaseEndpoint
	probes.BlobProxy = startIdentifierBlobProxy(t, s3Endpoint)
	noneAWS := filepath.Join(t.TempDir(), "aws-none")

	env := map[string]string{
		"DISPATCH_IDENTITY":                         "cookie",
		"DISPATCH_SERVER_URL":                       idRefCanonicalOrigin,
		"DISPATCH_SIGNIN_ISSUER":                    rig.issuerURL,
		"DISPATCH_SIGNIN_CLIENT_ID":                 rig.clientID,
		"DISPATCH_SIGNIN_CLIENT_SECRET":             rig.clientSecret,
		"DISPATCH_SIGNIN_GROUP":                     idRefPersonGroup,
		"DISPATCH_AGENT_SECRETS_URL":                rig.brokerFront.URL(),
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": rig.brokerAccountFile,
		"ENVOY_URL":                                 listenerProxy.URL(),
		"ENVOY_ACCOUNT_TOKEN_FILE":                  rig.listenerTokenFile,
		"DISPATCH_GITHUB_API_BASE":                  ghURL,
		"DISPATCH_FILE_STORE_BUCKET":                blobBucket,
		"DISPATCH_TEST_EMBEDDER_OFF":                "1",
		"AWS_ENDPOINT_URL_S3":                       probes.BlobProxy.URL(),
		"AWS_REGION":                                "us-east-1",
		"AWS_ACCESS_KEY_ID":                         "test",
		"AWS_SECRET_ACCESS_KEY":                     idRefS3Secret,
		"AWS_CONFIG_FILE":                           noneAWS,
		"AWS_SHARED_CREDENTIALS_FILE":               noneAWS,
		"AWS_EC2_METADATA_DISABLED":                 "true",
	}
	maps.Copy(env, identifierQuietBackground())
	idRefRegistryMu.Lock()
	envHooks := slices.Clone(idRefStackEnvHooks)
	idRefRegistryMu.Unlock()
	for _, contribute := range envHooks {
		contribute(t, role, env)
	}

	dispatchNATSURL := natsURL
	if opts.DisableNATS {
		dispatchNATSURL = ""
		env["DISPATCH_TEST_HOOKS"] = "1"
	}
	stack := &identifierRoleStack{
		Role:             role,
		Input:            input,
		Rig:              rig,
		DatabaseURL:      databaseURL,
		NATSServer:       natsSrv,
		NATSURL:          natsURL,
		Listener:         listener,
		Probes:           probes,
		natsDisabled:     opts.DisableNATS,
		listenerSessions: identifierListenerRegistrations{},
		dispatchEnv:      env,
		dispatchNATS:     dispatchNATSURL,
	}
	xactConn, err := pgx.Connect(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("%s connect to read the transaction snapshot: %v", role, err)
	}
	err = xactConn.QueryRow(context.Background(), `SELECT pg_current_snapshot()::text`).Scan(&stack.startXact)
	_ = xactConn.Close(context.Background())
	if err != nil {
		t.Fatalf("%s read the transaction snapshot: %v", role, err)
	}
	stack.launch(t, opts.GitHub)

	pool, err := pgxpool.New(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("%s open pgxpool: %v", role, err)
	}
	t.Cleanup(pool.Close)
	t.Cleanup(func() { stack.endRewriteRuns(t) })
	stack.Pool = pool
	stack.DirectHTTP = identifierDirectClient()
	stack.countRequests(stack.DirectHTTP)
	stack.startupDur = time.Since(t0)
	registerR4WindowStack(t, stack)

	stack.holdIdleDuties(t)
	if opts.GitHub {
		stack.awaitGitHubStartReading(t)
	}
	stack.awaitListenerReadyReport(t)
	setupBefore, err := identifierReadXact(context.Background(), stack.Pool)
	if err != nil {
		t.Fatalf("%s: %v", role, err)
	}
	stack.setupTime.Start = time.Now()
	stack.Creds = stack.signInAndMintTokens(t)
	identifierInventoryPhase(t, startPhase)
	stack.ensureSeedProject(t, idRefProjectKey)
	stack.ensureListenerSession(t, idRefSharedAgentSess)
	stack.ensureListenerSession(t, idRefBrokerSession)
	stack.setupTime.End = time.Now()
	setupAfter, err := identifierReadXact(context.Background(), stack.Pool)
	if err != nil {
		t.Fatalf("%s: %v", role, err)
	}
	stack.setupXacts = identifierXactWindow{Before: setupBefore, After: setupAfter}
	if opts.DisableNATS {
		// Every test-hook entry's builder publishes to idRefBrokerSession (actRowBuildWrite).
		probes.AgentRelay = stack.watchAgentRelay(t, idRefBrokerSession)
	}

	t.Logf("role %s ready in %s: dispatch_commit=%s dispatch_exe_sha256=%s listener_exe_sha256=%s schema_version=%d",
		role, stack.startupDur.Round(time.Millisecond), stack.Health.Commit, stack.BinarySHA[:12], stack.Listener.binarySHA[:12], stack.Health.SchemaVersion)
	t.Logf("role %s background settings: app=%t settle_delay=2s listener_agent_wait=0s ci_reconcile=%s ci_at_start=%s redelivery=%s delivery_reconcile=%s delivery_at_start=%s architecture_at_start=%s maintenance=%s edit_notice_quiet=%s process_heartbeat=%s (%s)",
		role, opts.GitHub, env["DISPATCH_TEST_CI_RECONCILE_INTERVAL"], env["DISPATCH_TEST_CI_RECONCILE_AT_START"], env["DISPATCH_TEST_REDELIVERY_INTERVAL"],
		env["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"], env["DISPATCH_TEST_RECONCILE_AT_START"], env["DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START"],
		env["DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"], env["DISPATCH_TEST_EDIT_NOTICE_QUIET"], env["DISPATCH_TEST_PROCESS_HEARTBEAT"], identifierProcessHeartbeatSource)

	t.Cleanup(func() {
		if t.Failed() {
			for _, process := range append(slices.Clone(stack.relaunched), stack.Process) {
				t.Logf("[%s] dispatch log tail:\n%s", role, tailLines(process.Output.String(), 40))
			}
		}
	})
	identifierInventoryPhase(t, "ready")
	return stack
}

// launch starts the stack's Dispatch process on its database, NATS and listener, with the GitHub
// App or without it, and binds the stack to that process: its executable, health, clock alignment
// and front door. A process it replaces stays among the stack's processes (relaunched).
func (s *identifierRoleStack) launch(t *testing.T, app bool) {
	t.Helper()
	identifierRehearsalCheckLaunch(t, s.Input)
	env := s.dispatchEnv
	if app {
		env = maps.Clone(env)
		env["DISPATCH_APP_CLIENT_ID"] = idRefGitHubAppClientID
		env["DISPATCH_APP_PEM_B64"] = s.Rig.githubPEM
	}
	launched := time.Now()
	proc := s.launchHoldingFill(t, func() *dispatchProcess {
		return startDispatchProcessWith(t, s.DatabaseURL, dispatchOptions{
			Binary:        s.Input.DispatchBin,
			NATSURL:       s.dispatchNATS,
			SkipProvision: true,
			SigningKey:    s.Rig.signingKey,
			Env:           env,
			Without:       []string{"DISPATCH_IDENTITY_HEADER_TRUSTED"},
		})
	})
	proc.waitHealthy(t)
	identifierRecordLaunchSpan(s.DatabaseURL, s.Input.Role, identifierTimeWindow{Start: launched, End: time.Now()})
	identifierServesDatabase(proc.url(""), s.DatabaseURL)
	identifierRecordLaunch(s.DatabaseURL, proc.Output)
	s.BinarySHA = verifyRunningProcessExecutable(t, "envoy-dispatch-"+s.Role, proc.Cmd.Process.Pid, s.Input.DispatchBin)
	s.Health = verifyDispatchProcessHealth(t, s.Role, proc, s.Input.DispatchCommit)
	s.ClockAlignment = identifierRecordProcessAlignment(t, s.Role, s.Input.DispatchCommit, proc)
	identifierRehearsalVerifyProcess(t, s.Input, proc, s.BinarySHA)
	backendURL, err := url.Parse(proc.url(""))
	if err != nil {
		t.Fatal(err)
	}
	if s.Process != nil {
		s.relaunched = append(s.relaunched, s.Process)
	}
	s.Process = proc
	s.FrontDoor = startTLSFrontDoor(t, s.Rig.serving, backendURL)
	s.HTTPClient = newFrontDoorClient(t, s.Rig.pool, s.FrontDoor, nil)
	s.countRequests(s.HTTPClient)
}

// dispatchPIDs is the pid of each Dispatch process s launched, the ones a relaunch replaced first,
// which a window's delta carries (identifierRequestEffectDelta.DispatchPIDs).
func (s *identifierRoleStack) dispatchPIDs() []int {
	var pids []int
	for _, process := range append(slices.Clone(s.relaunched), s.Process) {
		if process != nil {
			pids = append(pids, process.Cmd.Process.Pid)
		}
	}
	return pids
}

// identifierLaunchSpans is, by identifierDatabaseKey, each Dispatch process a stack launched on the
// database: the role of its build and the span from its launch to its first healthy answer, inside
// which it ran each migration of its build that the database did not hold.
var (
	identifierLaunchSpansMu sync.Mutex
	identifierLaunchSpans   = map[string][]identifierLaunchSpan{}
)

type identifierLaunchSpan struct {
	role string
	span identifierTimeWindow
}

func identifierRecordLaunchSpan(databaseURL, role string, span identifierTimeWindow) {
	identifierLaunchSpansMu.Lock()
	defer identifierLaunchSpansMu.Unlock()
	key := identifierDatabaseKey(databaseURL)
	identifierLaunchSpans[key] = append(identifierLaunchSpans[key], identifierLaunchSpan{role: role, span: span})
}

// identifierMigrationSpan is the span of the first process a stack launched on the database at
// databaseURL whose build is neither W's nor a historical seed's, zero where none was: W's build
// lacks the migrations of B's that W's schema lacks, and B's and the head's builds hold them, so
// that process ran them, and each column they add took its default, once, into every row the
// database held before it.
func identifierMigrationSpan(databaseURL string) identifierTimeWindow {
	identifierLaunchSpansMu.Lock()
	defer identifierLaunchSpansMu.Unlock()
	for _, launch := range identifierLaunchSpans[identifierDatabaseKey(databaseURL)] {
		if launch.role != "W" && !strings.HasPrefix(launch.role, "HISTORICAL-") {
			return launch.span
		}
	}
	return identifierTimeWindow{}
}

// relaunch stops the stack's Dispatch process by its own shutdown, calls beforeLaunch with it once
// it has exited, while no process serves the database, and starts the same build again on the same
// database, NATS and listener, with the GitHub App or without it. The stack keeps its sign-in, its
// fixture sessions, its fronts and its idle-duty leases, so a step after the relaunch meets the
// stack the steps before it left. A process with the App opens a rate-reading window of its own
// (githubWindowStart) and waits for its first reading, as a stack's start does; one without the
// App has no window.
func (s *identifierRoleStack) relaunch(t *testing.T, app bool, beforeLaunch func(stopped *dispatchProcess)) {
	t.Helper()
	stopped := s.Process
	select {
	case <-stopped.Exited:
	default:
		stopped.Terminate(t)
		stopped.WaitExit(t, "relaunch role "+s.Role)
	}
	beforeLaunch(stopped)
	s.githubWindowStart = time.Time{}
	if app {
		s.githubWindowStart = time.Now()
	}
	s.launch(t, app)
	if app {
		s.awaitGitHubStartReading(t)
	}
}

func (s *identifierRoleStack) stop(t testing.TB) {
	t.Helper()
	if s == nil || s.stopped {
		return
	}
	s.endRewriteRuns(t)
	s.stopped = true
	if s.Process != nil {
		select {
		case <-s.Process.Exited:
		default:
			s.Process.Terminate(t)
			s.Process.WaitExit(t, "stop role "+s.Role)
		}
	}
	if identifierEnforcingRole(s.Input.Role) {
		tokens, seeds := s.Rig.protectedTokens(), s.Rig.seedLinesOf(s.Role)
		var all []string
		for _, process := range append(slices.Clone(s.relaunched), s.Process) {
			if process != nil {
				identifierScanStoppedStderr(t, s.Role, process.Output.String(), tokens, seeds...)
				all = append(all, strings.Split(process.Output.String(), "\n")...)
			}
		}
		counts, problems := identifierSpelledSeedLines(all, seeds)
		for _, count := range counts {
			t.Logf("stop scan of %s: %s", s.Role, count)
		}
		for _, problem := range problems {
			t.Errorf("%s stop scan: %s", s.Role, problem)
		}
	}
	if s.Input.Role == "W" {
		identifierRetainWStderr(t, s.Role, append(slices.Clone(s.relaunched), s.Process))
	}
	for _, process := range append(slices.Clone(s.relaunched), s.Process) {
		if process != nil {
			identifierRecordRoutesHit(t, s.Input.Role, s.Role, process.Output.String())
		}
	}
	for _, record := range s.passes {
		record.settle()
	}
	if s.Listener != nil {
		select {
		case <-s.Listener.Exited:
		default:
			s.Listener.Terminate(t)
			s.Listener.WaitExit(t, "stop listener "+s.Role)
		}
	}
	if s.Rig.holdsFill(s.DatabaseURL) {
		var output strings.Builder
		for _, process := range append(slices.Clone(s.relaunched), s.Process) {
			if process != nil {
				output.WriteString(process.Output.String())
			}
		}
		if err := identifierFillPassRefusal(s.Role, output.String()); err != nil {
			t.Errorf("%v", err)
		}
	}
	s.releaseIdleDuties(t)
	if s.Pool != nil {
		s.Pool.Close()
		s.Pool = nil
	}
}

// identifierEnforcingRole reports whether role, a role input's (identifierRoleInput.Role), is the
// enforcement build: H, or P in production mode. W and B are unprotected baselines, so no scan
// holds their output to the protected identifiers.
func identifierEnforcingRole(role string) bool {
	return role == "H" || role == "P"
}

// identifierScanStoppedStderr scans raw, the whole stderr of an enforcement build's process that
// has exited, for every protected token, so a line logged after a request's own log slice was read
// is scanned too; the one line each of seeds names is scanned as identifierStderrLeaks says. label
// names the process in the findings. Each line a finding is in, and each line set aside, is logged
// by its message, method, route, status, User-Agent and request id, which name no value.
func identifierScanStoppedStderr(t testing.TB, label, raw string, tokens []identifierSideTokenPair, seeds ...identifierSeedLine) {
	t.Helper()
	lines := strings.Split(raw, "\n")
	var findings []identifierLeakFinding
	if len(tokens) > 0 {
		findings = identifierStderrLeaks(label, lines, tokens, seeds)
	}
	t.Logf("scanned %s stderr at its stop: %d lines sha256=%s protected_token_pairs=%d set_aside_seed_lines=%d findings=%d", label, len(lines), sha256HexString(raw), len(tokens), len(seeds), len(findings))
	named := func(kind string, i int) {
		f := parseSlogTextLine(lines[i])
		t.Logf("stop scan of %s, %s line[%d]: msg=%q method=%s route=%s status=%s user_agent=%s request_id=%s",
			label, kind, i, f["msg"], f["method"], f["route"], f["status"], f["user_agent"], f["request_id"])
	}
	for _, i := range slices.Sorted(maps.Keys(identifierSeedLineIndexes(lines, seeds))) {
		named("set-aside", i)
	}
	flagged := map[int]bool{}
	for _, f := range findings {
		rest, ok := strings.CutPrefix(f.Location, "line[")
		if index, _, found := strings.Cut(rest, "]"); ok && found {
			if i, err := strconv.Atoi(index); err == nil && !flagged[i] && i < len(lines) {
				flagged[i] = true
				named("finding", i)
			}
		}
	}
	if len(findings) != 0 {
		t.Errorf("%s stderr leaked a protected identifier: %s", label, formatLeakFindingsSummary(findings))
	}
}

// identifierSeedLine is a line the stop scan of Role's stack sets aside for Tokens, in one of two
// ways.
//
// Without Spelling, it is the access line of one seeding write that names, as its caller, the id a
// lone-CR probe then spells: the reply family's definition writer, whose ask only that session can
// write (reviewer.AskSubject's writerOf), so that session is the ask request's noted caller
// (bearerSessionActor, accesslog.Note). The line is that request's, by its method, path and
// User-Agent as the access line names them, logged before Before, the probe's window; Tokens are
// the probe's side tokens.
//
// With Spelling, it is the access line of the one request whose User-Agent is UserAgent, a value
// that names the request's case and that no other request of the run sends, since Dispatch logs a
// request id only for a browser timing request: a request that sent an ordinary spelling of a
// protected value, such as its LF spelling, which the line logs as it logs any value. Spelling is
// that spelling as the line writes it, and the stack's stderr must hold exactly one line that
// carries UserAgent (identifierSpelledSeedLines).
type identifierSeedLine struct {
	Role, Method, Path, UserAgent string
	Before                        time.Time
	Tokens                        []identifierSideTokenPair
	Spelling                      string
}

// names reports whether line is the seed's access line.
func (seed identifierSeedLine) names(line string) bool {
	fields := parseSlogTextLine(line)
	if fields["msg"] != "dispatch: request" || fields["user_agent"] != seed.UserAgent {
		return false
	}
	if seed.Spelling != "" {
		return true
	}
	at, err := time.Parse(time.RFC3339Nano, fields["time"])
	return err == nil && at.Before(seed.Before) && fields["method"] == seed.Method && fields["path"] == seed.Path
}

// identifierSeedLineIndexes is, by its index in lines, the first line each of seeds names.
func identifierSeedLineIndexes(lines []string, seeds []identifierSeedLine) map[int]identifierSeedLine {
	setAside := map[int]identifierSeedLine{}
	for _, seed := range seeds {
		for i, line := range lines {
			if _, taken := setAside[i]; !taken && seed.names(line) {
				setAside[i] = seed
				break
			}
		}
	}
	return setAside
}

// identifierSpelledSeedLines counts, for each of seeds with a Spelling, the lines of lines, a stopped
// stack's whole stderr, that carry its User-Agent and how many of those are its access line, one
// count line each, and is a problem for each whose lines are not exactly that one access line: such
// a set-aside names no one request's line. Both name the User-Agent and the counts, never a value.
func identifierSpelledSeedLines(lines []string, seeds []identifierSeedLine) (counts, problems []string) {
	for _, seed := range seeds {
		if seed.Spelling == "" {
			continue
		}
		carried, access := 0, 0
		for _, line := range lines {
			if parseSlogTextLine(line)["user_agent"] == seed.UserAgent {
				carried++
				if seed.names(line) {
					access++
				}
			}
		}
		count := fmt.Sprintf("the spelled set-aside of request %s finds %d line(s) carrying its User-Agent, %d of them access lines", seed.UserAgent, carried, access)
		counts = append(counts, count)
		if carried != 1 || access != 1 {
			problems = append(problems, count+", want exactly one access line")
		}
	}
	return counts, problems
}

// identifierStderrLeaks is each finding of tokens in lines, a stopped process's stderr, but in the
// first line each of seeds names. A seed without Spelling sets that line aside for its own tokens,
// and it is scanned for every other token and for each CR spelling of the seed's, raw or escaped
// (its left token followed by a CR, a CR followed by its right one). A seed with Spelling has that
// line scanned for every token with each place it writes Spelling left out, so the line passes
// only where the seed's tokens stand in that exact spelling. A second line holding the seed's
// tokens, the seed's own line among them, is scanned as any line is.
func identifierStderrLeaks(label string, lines []string, tokens []identifierSideTokenPair, seeds []identifierSeedLine) []identifierLeakFinding {
	cfg := identifierLeakScanConfig{CaseID: "stop/" + label, Tokens: tokens}
	setAside := identifierSeedLineIndexes(lines, seeds)
	scanned := slices.Clone(lines)
	for i := range setAside {
		scanned[i] = ""
	}
	findings := scanDispatchLogLines(scanned, cfg)
	for _, i := range slices.Sorted(maps.Keys(setAside)) {
		seed := setAside[i]
		line, kept := lines[i], tokens
		if seed.Spelling != "" {
			line = strings.ReplaceAll(line, seed.Spelling, "")
			kept = append(slices.Clone(tokens), seed.Tokens...)
		} else {
			kept = nil
			for _, tok := range tokens {
				if !slices.Contains(seed.Tokens, tok) {
					kept = append(kept, tok)
				}
			}
			for _, tok := range seed.Tokens {
				if tok.Left != "" {
					kept = append(kept, identifierSideTokenPair{FieldID: tok.FieldID, Left: tok.Left + "\r"})
				}
				if tok.Right != "" {
					kept = append(kept, identifierSideTokenPair{FieldID: tok.FieldID, Right: "\r" + tok.Right})
				}
			}
		}
		for _, finding := range scanDispatchLogLines([]string{line}, identifierLeakScanConfig{CaseID: cfg.CaseID, Tokens: kept}) {
			finding.Location = fmt.Sprintf("line[%d]", i) + strings.TrimPrefix(finding.Location, "line[0]")
			findings = append(findings, finding)
		}
	}
	return findings
}

// setAsideSeedLine records seed, whose line the stop scan of seed.Role's stack sets aside.
func (r *identifierSharedRig) setAsideSeedLine(seed identifierSeedLine) {
	r.protectedMu.Lock()
	defer r.protectedMu.Unlock()
	r.seedLines = append(r.seedLines, seed)
}

func (r *identifierSharedRig) seedLinesOf(role string) []identifierSeedLine {
	r.protectedMu.Lock()
	defer r.protectedMu.Unlock()
	var out []identifierSeedLine
	for _, seed := range r.seedLines {
		if seed.Role == role {
			out = append(out, seed)
		}
	}
	return out
}

// identifierRetainWStderr keeps the whole stderr of each of a W stack's processes, a relaunch's
// replaced ones among them, and of each W process a seed starts apart from its stack, in the
// private store (identifierPrivateAnswerStore.retainStderr), where the store is on: each process
// logs the server_processes row it registered and deregistered, so a later window's prune of a row
// no stack stopped names the W process that left it.
func identifierRetainWStderr(t testing.TB, label string, processes []*dispatchProcess) {
	t.Helper()
	store, err := identifierPrivateAnswersGlobal()
	if store == nil || err != nil {
		return
	}
	for _, process := range processes {
		if process == nil {
			continue
		}
		if _, err := store.retainStderr(label, process.Output.String()); err != nil {
			t.Errorf("%s stderr not kept in the private store: %v", label, err)
		}
	}
}

// identifierRoutesHitDir holds, in the evidence directory, the routes each Dispatch process the run
// stopped served, under its build's role (identifierRecordRoutesHit): cmd/identifier-shard-reach
// reads a shard's records as the routes its run reached on H and on B, from which it judges whether
// a later merge of main reaches the shard.
const identifierRoutesHitDir = "routes-hit"

var idRefRoutesHit struct {
	mu     sync.Mutex
	counts map[string]int
}

// identifierRecordRoutesHit writes the routes raw, the whole output of a stopped Dispatch process
// of the build role that ran under label, served (identifierRoutesHit), one pair a line, to
// routes-hit/<role>/<label>-<n>.txt in the evidence directory, where n counts the role's processes
// of that label (identifierFileLabel names both). A run with no evidence directory writes none.
func identifierRecordRoutesHit(t testing.TB, role, label, raw string) {
	t.Helper()
	evidence := strings.TrimSpace(os.Getenv(idRefEvidenceDirEnv))
	if evidence == "" {
		return
	}
	dir := filepath.Join(evidence, identifierRoutesHitDir, identifierFileLabel(role))
	label = identifierFileLabel(label)
	idRefRoutesHit.mu.Lock()
	if idRefRoutesHit.counts == nil {
		idRefRoutesHit.counts = map[string]int{}
	}
	idRefRoutesHit.counts[dir+"\x00"+label]++
	n := idRefRoutesHit.counts[dir+"\x00"+label]
	idRefRoutesHit.mu.Unlock()
	var body strings.Builder
	for _, pair := range identifierRoutesHit(raw) {
		body.WriteString(pair + "\n")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Errorf("routes-hit record of %s %s: %v", role, label, err)
		return
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.txt", label, n))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.Errorf("routes-hit record of %s %s: %v", role, label, err)
		return
	}
	if _, err := f.WriteString(body.String()); err != nil {
		_ = f.Close()
		t.Errorf("routes-hit record %s: %v", path, err)
		return
	}
	if err := f.Close(); err != nil {
		t.Errorf("routes-hit record %s: %v", path, err)
	}
}

// protectTokens records tokens as the side tokens of a lone-CR identifier the run sent or seeded,
// so each enforcement build's stop scans its whole stderr for them. sendBuiltWitnessed records a
// request's own (protectSent); a case records what it seeds another way: a stored row, listener
// state, a request it sends itself.
func (r *identifierSharedRig) protectTokens(tokens ...identifierSideTokenPair) {
	r.protectedMu.Lock()
	defer r.protectedMu.Unlock()
	if r.protectedSeen == nil {
		r.protectedSeen = map[[2]string]bool{}
	}
	for _, tok := range tokens {
		key := [2]string{tok.Left, tok.Right}
		if (tok.Left == "" && tok.Right == "") || r.protectedSeen[key] {
			continue
		}
		r.protectedSeen[key] = true
		r.protected = append(r.protected, tok)
	}
}

// protectSent records req's side tokens where req sends a lone CR (identifierRequestHoldsLoneCR).
func (r *identifierSharedRig) protectSent(req identifierBuiltRequest) {
	if identifierRequestHoldsLoneCR(req) {
		r.protectTokens(req.SideTokens...)
	}
}

func (r *identifierSharedRig) protectedTokens() []identifierSideTokenPair {
	r.protectedMu.Lock()
	defer r.protectedMu.Unlock()
	return slices.Clone(r.protected)
}

// identifierRequestHoldsLoneCR reports whether req sends a lone CR where Dispatch reads one: in its
// target (identifierTargetHoldsLoneCR), in its body (identifierBodyHoldsLoneCR), or as a \r escape
// in a body Dispatch reads as JSON. Only such a request's side tokens are a protected identifier's:
// an ordinary, LF or CRLF form carries side tokens of its own, and an enforcement build logs that
// accepted value as it logs any other (the access log's caller, an interrupt's turn_id).
func identifierRequestHoldsLoneCR(req identifierBuiltRequest) bool {
	contentType := req.Headers.Get("Content-Type")
	return identifierTargetHoldsLoneCR(req.Path) || identifierBodyHoldsLoneCR(contentType, req.Body) ||
		(contentType == "" || strings.Contains(contentType, "json")) && famReplayHoldsEscapedLoneCR(req.Body)
}

// identifierLoneCRSend is one request the shared send path sent with a lone CR in an identifier and
// no side token: the test that sent it, the stack it went to, its method, a digest of its target,
// the request's key (identifierRequestKey), and the identifier text on each side of each such lone
// CR (identifierLoneCRSides).
type identifierLoneCRSend struct {
	Test, Role, Method, TargetSHA256, Key string
	Sides                                 [][2]string
}

// noteLoneCRSend records req, which test sent to role's stack, where it sends a lone CR in an
// identifier with identifier text beside it (identifierSentLoneCRValues), carries no side token,
// and gives no reason it carries none (UnprotectedLoneCR). A request with side tokens is protected
// as it is sent (protectSent); one this records must be held by a protected or scanned token, or
// its enforcement build's answer scanned by the lone-CR layer, by the run's end
// (loneCRSendFindings).
func (r *identifierSharedRig) noteLoneCRSend(test, role string, req identifierBuiltRequest) {
	if req.UnprotectedLoneCR != "" || slices.ContainsFunc(req.SideTokens, func(tok identifierSideTokenPair) bool { return tok.Left != "" || tok.Right != "" }) {
		return
	}
	var sides [][2]string
	for _, value := range identifierSentLoneCRValues(req, r.inventory) {
		sides = append(sides, identifierLoneCRSides(value)...)
	}
	if len(sides) == 0 {
		return
	}
	r.protectedMu.Lock()
	defer r.protectedMu.Unlock()
	r.loneCRSends = append(r.loneCRSends, identifierLoneCRSend{Test: test, Role: role, Method: req.Method, TargetSHA256: sha256HexString(req.Path), Key: identifierRequestKey(req), Sides: sides})
}

// identifierRequestKey names req by a digest of its method, target and body, which every stack's
// copy of one request shares.
func identifierRequestKey(req identifierBuiltRequest) string {
	return sha256HexString(req.Method + "\x00" + req.Path + "\x00" + req.Body)
}

// identifierLoneCRLayerScans holds the keys (identifierRequestKey) of the requests whose
// enforcement build's answer and lines the lone-CR layer scanned (identifierNoteLoneCRLayerScan).
var identifierLoneCRLayerScans struct {
	mu   sync.Mutex
	keys map[string]bool
}

// identifierNoteLoneCRLayerScan records that the lone-CR layer scanned an enforcement build's
// answer to req and its lines, which holds req's lone-CR value where no side token can.
func identifierNoteLoneCRLayerScan(req identifierBuiltRequest) {
	identifierLoneCRLayerScans.mu.Lock()
	defer identifierLoneCRLayerScans.mu.Unlock()
	if identifierLoneCRLayerScans.keys == nil {
		identifierLoneCRLayerScans.keys = map[string]bool{}
	}
	identifierLoneCRLayerScans.keys[identifierRequestKey(req)] = true
}

func identifierLoneCRLayerScanned(key string) bool {
	identifierLoneCRLayerScans.mu.Lock()
	defer identifierLoneCRLayerScans.mu.Unlock()
	return identifierLoneCRLayerScans.keys[key]
}

// identifierSentLoneCRValues is each value req sends that holds a lone CR where its route reads an
// identifier. Where the inventory names req's route, that is each value in one of the route's
// identifier slots (identifierRequestLoneCRValues), so free text is in none. Where it names none, no
// slot list says which values the route reads, so it is each sent value (identifierSentValues) that
// holds one.
func identifierSentLoneCRValues(req identifierBuiltRequest, entries map[string]identifierInventoryEntry) []string {
	if route, _, _, ok := identifierRouteOf(req, entries); ok && len(route) > 0 {
		return identifierRequestLoneCRValues(req, entries)
	}
	return identifierSentValues(req, r4StringHoldsLoneCR)
}

// identifierSentValues is each path segment, query value, JSON string and multipart field that is no
// file of req, or its whole body where that is neither JSON nor multipart, for which keep is true.
func identifierSentValues(req identifierBuiltRequest, keep func(string) bool) []string {
	var out []string
	add := func(value string) {
		if keep(value) {
			out = append(out, value)
		}
	}
	if target, err := url.Parse(req.Path); err == nil {
		for _, segment := range strings.Split(target.EscapedPath(), "/") {
			if value, err := url.PathUnescape(segment); err == nil {
				add(value)
			}
		}
		for _, values := range target.Query() {
			for _, value := range values {
				add(value)
			}
		}
	} else if decoded, ok := percentDecodeAll(req.Path); ok {
		add(decoded)
	}
	if _, params, err := mime.ParseMediaType(req.Headers.Get("Content-Type")); err == nil && params["boundary"] != "" {
		reader := multipart.NewReader(strings.NewReader(req.Body), params["boundary"])
		for {
			part, err := reader.NextPart()
			if err != nil {
				return out
			}
			if part.FileName() == "" {
				if value, err := io.ReadAll(part); err == nil {
					add(string(value))
				}
			}
		}
	}
	body, err := decodeStrictJSON([]byte(req.Body))
	if err != nil {
		add(req.Body)
		if decoded, ok := unquoteJSONStringOrEmbedded(req.Body); ok {
			add(decoded)
		}
		return out
	}
	var walk func(node any)
	walk = func(node any) {
		switch v := node.(type) {
		case string:
			add(v)
		case []any:
			for _, item := range v {
				walk(item)
			}
		case map[string]any:
			for _, item := range v {
				walk(item)
			}
		}
	}
	walk(body)
	return out
}

// identifierSentBackslashRValues is each value req sends (identifierSentValues) that holds a literal
// backslash-r, whose count bounds the exemption the lone-CR layer gives in its scan of req's answer
// and lines (identifierLoneCRPlaces).
func identifierSentBackslashRValues(req identifierBuiltRequest) []string {
	return identifierSentValues(req, func(value string) bool { return strings.Contains(value, `\r`) })
}

// identifierLoneCRSides is the identifier text on each side of each lone CR value holds: the bytes
// up to the nearest control byte, space or double quote. A lone CR with no such text on either side,
// as an "only" form sends, names no identifier and has none.
func identifierLoneCRSides(value string) [][2]string {
	text := func(b byte) bool { return b > ' ' && b != 0x7f && b != '"' }
	var out [][2]string
	for i := range len(value) {
		if value[i] != '\r' || (i+1 < len(value) && value[i+1] == '\n') {
			continue
		}
		start, end := i, i+1
		for start > 0 && text(value[start-1]) {
			start--
		}
		for end < len(value) && text(value[end]) {
			end++
		}
		if start < i || end > i+1 {
			out = append(out, [2]string{value[start:i], value[i+1 : end]})
		}
	}
	return out
}

// identifierLoneCRSidesHeld reports whether tokens hold each lone CR of sides: a side of some token
// is found in the text on one side of it.
func identifierLoneCRSidesHeld(sides [][2]string, tokens []identifierSideTokenPair) bool {
	for _, side := range sides {
		held := slices.ContainsFunc(tokens, func(tok identifierSideTokenPair) bool {
			for _, part := range []string{tok.Left, tok.Right} {
				if part != "" && (strings.Contains(side[0], part) || strings.Contains(side[1], part)) {
					return true
				}
			}
			return false
		})
		if !held {
			return false
		}
	}
	return true
}

// loneCRSendFindings counts the sends noteLoneCRSend recorded by what holds them, and is one failure
// for each whose lone CRs neither a protected token (protectTokens) nor a token some layered leak
// scan looked for (identifierLeakScanned) holds, and whose request no enforcement build's answer the
// lone-CR layer scanned (identifierNoteLoneCRLayerScan) was to, named by the family that sent it:
// the first element of its test's name under the top-level test. No failure names a sent value.
func (r *identifierSharedRig) loneCRSendFindings() (counts identifierLoneCRSendCounts, findings []string) {
	protected, scanned := r.protectedTokens(), identifierLeakScanned.all()
	r.protectedMu.Lock()
	sends := slices.Clone(r.loneCRSends)
	r.protectedMu.Unlock()
	counts.Recorded = len(sends)
	for _, send := range sends {
		switch {
		case identifierLoneCRSidesHeld(send.Sides, protected):
			counts.Protected++
			continue
		case identifierLoneCRSidesHeld(send.Sides, scanned):
			counts.Scanned++
			continue
		case identifierLoneCRLayerScanned(send.Key):
			counts.LoneCRLayer++
			continue
		}
		family := send.Test
		if parts := strings.Split(send.Test, "/"); len(parts) > 1 {
			family = parts[1]
		}
		findings = append(findings, fmt.Sprintf("family %s sent a lone-CR value in an identifier that is neither a protected side token, nor scanned by the layered leak scan, nor in a request whose enforcement build's answer the lone-CR layer scanned: %s (target sha256=%s) to %s, case %s",
			family, send.Method, send.TargetSHA256, send.Role, send.Test))
	}
	return counts, findings
}

// identifierLoneCRSendCounts is how many sends noteLoneCRSend recorded, and how many of them a
// protected token held, a token a layered leak scan looked for held, and the lone-CR layer's scan
// of their enforcement build's answer held, each send counted once, in that order.
type identifierLoneCRSendCounts struct {
	Recorded, Protected, Scanned, LoneCRLayer int
}

// identifierReturnedMember is a place where an exact read returns the stored value it looked up, and
// that value as the place holds it: a member of the answer's body by its JSON path, as
// scanRefusalBody names it, or one value of a header by the header's name.
type identifierReturnedMember struct {
	Path, Header, Value string
}

// identifierLeakScan runs the layered leak scan (scanIdentifierLeaks) for tokens over an enforcement
// build's answer to sent and the Dispatch lines it logged while it answered, and, where sent holds a
// raw lone CR (identifierRequestHoldsLoneCR), the lone-CR scan (identifierLoneCRPlaces); it logs
// their counts as leak-scan and fails t on a finding. Each of returned is left out of both scans
// only where it holds its value exactly: a body member through identifierStructuredException, a
// header value by leaving that one value out. A returned place the answer does not hold fails t,
// and so does a refused answer given any, since a refusal returns no stored value; so the stored
// value may stand only where a successful read returns it.
func identifierLeakScan(t testing.TB, caseID string, sent identifierBuiltRequest, ans httpAnswer, lines []string, tokens []identifierSideTokenPair, returned ...identifierReturnedMember) {
	t.Helper()
	cfg := identifierLeakScanConfig{CaseID: caseID, Tokens: tokens, StructuredExceptions: slices.Clone(sent.StructuredExceptions)}
	header := ans.header
	if len(returned) > 0 && ans.status >= http.StatusBadRequest {
		t.Errorf("%s: the answer is a %d refusal, which returns no stored value, so none of its %d returned places is left out", caseID, ans.status, len(returned))
		returned = nil
	}
	var root any
	for _, member := range returned {
		if member.Header != "" {
			values := header.Values(member.Header)
			at := slices.Index(values, member.Value)
			if at < 0 {
				t.Errorf("%s: the returned header %s holds no value the read returns", caseID, member.Header)
				continue
			}
			header = header.Clone()
			if kept := slices.Delete(slices.Clone(values), at, at+1); len(kept) > 0 {
				header[http.CanonicalHeaderKey(member.Header)] = kept
			} else {
				header.Del(member.Header)
			}
			continue
		}
		if root == nil {
			var err error
			if root, err = decodeStrictJSON(ans.body); err != nil {
				t.Errorf("%s: the answer whose members return the stored value is no JSON: %v", caseID, err)
			}
		}
		if _, ok := identifierJSONPathValue(root, member.Path); !ok {
			t.Errorf("%s: the returned member %s names no member of the answer", caseID, member.Path)
		}
		cfg.StructuredExceptions = append(cfg.StructuredExceptions, identifierStructuredException{JSONPath: member.Path, CallerReadSHA: sha256HexString(member.Value)})
	}
	headerValues := 0
	for _, values := range ans.header {
		headerValues += len(values)
	}
	findings := scanIdentifierLeaks(ans.body, header, lines, cfg)
	loneCR := identifierRequestHoldsLoneCR(sent)
	var places []string
	if loneCR {
		places = identifierLoneCRPlaces(ans.body, header, lines, cfg.StructuredExceptions, identifierSentBackslashRValues(sent))
		identifierNoteLoneCRLayerScan(sent)
	}
	t.Logf("leak-scan %s: body_bytes=%d header_values=%d log_lines=%d protected_token_pairs=%d returned_members=%d findings=%d lone_cr_scan=%t lone_cr_places=%d",
		caseID, len(ans.body), headerValues, len(lines), len(tokens), len(returned), len(findings), loneCR, len(places))
	if len(findings) != 0 {
		t.Errorf("%s: the layered leak scan found a protected identifier: %s", caseID, formatLeakFindingsSummary(findings))
	}
	if len(places) != 0 {
		t.Errorf("%s: a lone CR the request sent reaches the enforcement build's answer or lines at %s", caseID, strings.Join(places, ", "))
	}
}

// identifierSuccessorLink is the Link a successful /api/v1 answer carries for successor, the
// /api/v2 path and query its route's Successor names with the request's own values in place, as
// api's successorLink fills it (v1_successor.go): rel successor-version, nothing else.
func identifierSuccessorLink(successor string) string {
	return "</api/v2" + successor + `>; rel="successor-version"`
}

// TestIdentifierLoneCRSendsNeedAProtectedOrScannedToken is the control of the shared send path's
// check (identifierSharedRig.noteLoneCRSend, loneCRSendFindings): a probe family that sends a lone-CR
// identifier with no side token and neither protects nor scans it fails by its name, on a route the
// inventory names and in the body, path or multipart field of routes it names none of, and so does
// one whose other request's answer the lone-CR layer scanned; a send with side tokens, one a token
// protected or scanned after it was sent holds, one whose own answer the lone-CR layer scanned, an
// "only" form, free text, a lone CR in a file part and a send that gives its reason pass, each
// counted by what holds it.
func TestIdentifierLoneCRSendsNeedAProtectedOrScannedToken(t *testing.T) {
	rig := &identifierSharedRig{inventory: map[string]identifierInventoryEntry{
		"labels": {ID: "labels", Method: http.MethodPost, Pattern: "/api/v1/issues", Field: "labels[]"},
	}}
	issue := func(label, title string) identifierBuiltRequest {
		raw, err := json.Marshal(map[string]any{"labels": []string{label}, "title": title})
		if err != nil {
			t.Fatal(err)
		}
		return identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues", Body: string(raw)}
	}
	send := func(family string, req identifierBuiltRequest) {
		rig.noteLoneCRSend("TestIdentifierRefusalsLive/"+family+"/case", "H", req)
	}
	send("probe-unprotected", issue("LCPROBEA\rLCPROBEB", "Probe"))
	send("probe-unrouted-body", identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v2/projects/P/legion-outages",
		Body: `{"actor":{"kind":"session","id":"LCOUTA\rLCOUTB"}}`})
	send("probe-unrouted-path", identifierBuiltRequest{Method: http.MethodGet, Path: "/api/v1/agents/LCPATHA%0DLCPATHB/interrupts"})
	multipartForm := func(field, file string) identifierBuiltRequest {
		body := "--B\r\nContent-Disposition: form-data; name=\"name\"\r\n\r\n" + field + "\r\n" +
			"--B\r\nContent-Disposition: form-data; name=\"file\"; filename=\"f.png\"\r\nContent-Type: image/png\r\n\r\n" + file + "\r\n--B--\r\n"
		return identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/unrouted/uploads", Headers: http.Header{"Content-Type": {"multipart/form-data; boundary=B"}}, Body: body}
	}
	send("probe-unrouted-multipart", multipartForm("LCMPA\rLCMPB", "png"))
	send("binary-file-part", multipartForm("clean", "\x89PNG\rBINARY\x1a"))
	withTokens := issue("LCTOKA\rLCTOKB", "Probe")
	withTokens.SideTokens = []identifierSideTokenPair{{FieldID: "labels[]", Left: "LCTOKA", Right: "LCTOKB"}}
	send("side-tokens", withTokens)
	send("protected-later", issue("LCPROTA\rLCPROTB", "Probe"))
	rig.protectTokens(identifierSideTokenPair{FieldID: "labels[]", Left: "LCPROTA", Right: "LCPROTB"})
	send("scanned-later", issue("\rLCSCANB", "Probe"))
	scanIdentifierLeaks(nil, nil, nil, identifierLeakScanConfig{CaseID: "scanned-later", Tokens: []identifierSideTokenPair{{FieldID: "labels[]", Right: "LCSCANB"}}})
	send("only", issue("\r", "Probe"))
	send("free-text", issue("clean", "LCFREEA\rLCFREEB"))
	declared := issue("LCOWNA\rLCOWNB", "Probe")
	declared.UnprotectedLoneCR = "the probe's own reason"
	send("declared", declared)
	layered := issue("LCLAYERA\rLCLAYERB", "Probe")
	send("layer-scanned", layered)
	identifierNoteLoneCRLayerScan(layered)
	send("layer-other-request", issue("LCLAYOA\rLCLAYOB", "Probe"))
	identifierNoteLoneCRLayerScan(issue("LCLAYOA\rLCLAYOB", "Another"))

	counts, findings := rig.loneCRSendFindings()
	if want := (identifierLoneCRSendCounts{Recorded: 8, Protected: 1, Scanned: 1, LoneCRLayer: 1}); counts != want {
		t.Errorf("counts %+v, want %+v: 8 sends with an identifier's lone CR and no side token or reason, one held by each of a protected token, a scanned token and the lone-CR layer", counts, want)
	}
	var named []string
	for _, finding := range findings {
		t.Logf("control finding: %s", finding)
		for _, value := range []string{"LCPROBE", "LCOUT", "LCPATH", "LCMP", "LCLAYO"} {
			if strings.Contains(finding, value) {
				t.Errorf("finding %q names a sent value", finding)
			}
		}
		named = append(named, strings.Fields(finding)[1])
	}
	if want := []string{"probe-unprotected", "probe-unrouted-body", "probe-unrouted-path", "probe-unrouted-multipart", "layer-other-request"}; !slices.Equal(named, want) {
		t.Errorf("findings name families %q, want %q", named, want)
	}
}

// TestIdentifierLeakScanLeavesOutOnlyTheReturnedMembers holds the leak scan of an exact read
// (identifierLeakScan) to its returned places: the stored value passes at the member that returns
// it and at the successor Link the read's own value fills, and fails anywhere else in the body, at
// that member holding another value, in a second header, in a log line and in the Link of a refused
// read; a returned path or header that names no part of the answer fails.
func TestIdentifierLeakScanLeavesOutOnlyTheReturnedMembers(t *testing.T) {
	const stored = "LSRETA\rLSRETB"
	tokens := []identifierSideTokenPair{{FieldID: "?label", Left: "LSRETA", Right: "LSRETB"}}
	issues := func(label, title string) []byte {
		raw, err := json.Marshal(map[string]any{"items": []any{map[string]any{"labels": []string{label}, "title": title}}})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	returned := []identifierReturnedMember{{Path: "$.items[0].labels[0]", Value: stored}}
	link := identifierSuccessorLink("/issues/K-1/artifacts?slug=" + url.QueryEscape(stored))
	withLink := append(slices.Clone(returned), identifierReturnedMember{Header: "Link", Value: link})
	for _, c := range []struct {
		name    string
		ans     httpAnswer
		lines   []string
		members []identifierReturnedMember
		fails   bool
	}{
		{"the stored value where the read returns it", httpAnswer{status: http.StatusOK, body: issues(stored, "Clean")}, []string{`msg="dispatch: request" status=200`}, returned, false},
		{"the stored value at another member too", httpAnswer{status: http.StatusOK, body: issues(stored, stored)}, nil, returned, true},
		{"another value at the returned member", httpAnswer{status: http.StatusOK, body: issues("LSRETA-other", "Clean")}, nil, returned, true},
		{"no member removed", httpAnswer{status: http.StatusOK, body: issues(stored, "Clean")}, nil, nil, true},
		{"a returned path that names no member", httpAnswer{status: http.StatusOK, body: []byte(`{"items":[]}`)}, nil, returned, true},
		{"the stored value in a header", httpAnswer{status: http.StatusOK, header: http.Header{"X-Probe": {"LSRETB"}}, body: issues(stored, "Clean")}, nil, returned, true},
		{"the stored value in a log line", httpAnswer{status: http.StatusOK, body: issues(stored, "Clean")}, []string{`msg="dispatch: request" label="LSRETA\rLSRETB"`}, returned, true},
		{"the successor Link the read's own value fills", httpAnswer{status: http.StatusOK, header: http.Header{"Link": {link}}, body: issues(stored, "Clean")}, nil, withLink, false},
		{"the Link's value in a second header", httpAnswer{status: http.StatusOK, header: http.Header{"Link": {link}, "X-Probe": {link}}, body: issues(stored, "Clean")}, nil, withLink, true},
		{"the Link of a refused read", httpAnswer{status: http.StatusBadRequest, header: http.Header{"Link": {link}}, body: []byte(`{"code":"LABELS_INPUT","error":"refused"}`)}, nil, []identifierReturnedMember{{Header: "Link", Value: link}}, true},
		{"a returned Link the answer lacks", httpAnswer{status: http.StatusOK, body: issues(stored, "Clean")}, nil, withLink, true},
	} {
		failures := identifierRunSoftly(t, func(tb testing.TB) {
			identifierLeakScan(tb, "probe/"+c.name, identifierBuiltRequest{Method: http.MethodGet, Path: "/api/v1/issues?label=LSRETA%0DLSRETB"}, c.ans, c.lines, tokens, c.members...)
		})
		if (failures != 0) != c.fails {
			t.Errorf("%s: %d failures, want failing=%t", c.name, failures, c.fails)
		}
	}
}

// TestIdentifierLeakScanFindsALoneCRTheRequestSent holds the lone-CR scan of identifierLeakScan
// (identifierLoneCRPlaces) to the requests that send a raw lone CR: a probe that sends a bare CR,
// the "only" form, which no side token names, fails by name where the head logs it in a line, puts
// it in its body or spells it as %0D in a header; LF and CRLF pass, and so does a returned member;
// a request that sends only a literal backslash-r is never held to it; and one that sends a bare CR
// beside a literal backslash-r, with text around it or bare, passes where the head writes that
// literal back, and fails by name where the head's output holds the bare CR escaped too.
func TestIdentifierLeakScanFindsALoneCRTheRequestSent(t *testing.T) {
	only := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues", Body: `{"labels":["\r"]}`}
	literal := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues", Body: `{"labels":["LBSA\\rLBSB"]}`}
	both := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues", Body: `{"labels":["\r","LBSA\\rLBSB"]}`}
	bare := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues", Body: `{"labels":["\r","\\r"]}`}
	refused := []byte(`{"code":"LABELS_INPUT","error":"each label must hold no lone carriage return"}`)
	access := `time=2026-12-21T10:00:00.000Z level=INFO msg="dispatch: request" method=POST route=/api/v1/issues path=/api/v1/issues status=400`
	for _, c := range []struct {
		name     string
		sent     identifierBuiltRequest
		ans      httpAnswer
		lines    []string
		returned []identifierReturnedMember
		place    string
	}{
		{"probe: a bare CR logged in a line", only, httpAnswer{status: http.StatusBadRequest, body: refused}, []string{access, `time=2026-12-21T10:00:00.001Z level=WARN msg="labels refused" label="\r"`}, nil, "line[1]"},
		{"probe: a bare CR in the body", only, httpAnswer{status: http.StatusBadRequest, body: []byte(`{"code":"LABELS_INPUT","error":"label \"\r\" refused"}`)}, []string{access}, nil, "body $.error"},
		{"probe: a bare CR spelled %0D in a header", only, httpAnswer{status: http.StatusBadRequest, header: http.Header{"Link": {"</api/v2/issues?label=%0D>"}}, body: refused}, []string{access}, nil, "header Link[0]"},
		{"an LF and a CRLF", only, httpAnswer{status: http.StatusBadRequest, body: []byte(`{"code":"LABELS_INPUT","error":"a\nb\r\nc"}`)}, []string{access, `msg="note" text="a\nb\r\nc"`}, nil, ""},
		{"a returned member", only, httpAnswer{status: http.StatusOK, body: []byte(`{"labels":["LRA\rLRB"]}`)}, []string{access}, []identifierReturnedMember{{Path: "$.labels[0]", Value: "LRA\rLRB"}}, ""},
		{"control: a literal backslash-r the request sent", literal, httpAnswer{status: http.StatusCreated, body: []byte(`{"labels":["LBSA\\rLBSB"]}`)}, []string{access, `msg="note" label="LBSA\\rLBSB"`}, nil, ""},
		{"control: a literal backslash-r sent beside a bare CR", both, httpAnswer{status: http.StatusBadRequest, body: []byte(`{"code":"LABELS_INPUT","error":"label \"LBSA\\rLBSB\" refused"}`)}, []string{access, `msg="note" label="LBSA\\rLBSB"`}, nil, ""},
		{"probe: a bare CR logged beside a sent literal backslash-r", both, httpAnswer{status: http.StatusBadRequest, body: refused}, []string{access, `msg="note" label="LBSA\\rLBSB" other="\r"`}, nil, "line[1]"},
		{"control: a sent bare backslash-r written back", bare, httpAnswer{status: http.StatusBadRequest, body: refused}, []string{access, `msg="note" label="\\r"`}, nil, ""},
		{"probe: an escaped bare CR beside a sent bare backslash-r", bare, httpAnswer{status: http.StatusBadRequest, body: refused}, []string{access, `msg="labels refused" label="\r"`}, nil, "line[1]"},
	} {
		var failed []string
		identifierRunSoftly(t, func(tb testing.TB) {
			witness := &identifierFailureWitness{TB: tb, failed: func(msg string) { failed = append(failed, msg) }}
			identifierLeakScan(witness, "probe/"+c.name, c.sent, c.ans, c.lines, nil, c.returned...)
		})
		switch {
		case c.place == "" && len(failed) != 0:
			t.Errorf("%s: failed %q, want it to pass", c.name, failed)
		case c.place != "" && (len(failed) != 1 || !strings.Contains(failed[0], "a lone CR the request sent reaches") || !strings.Contains(failed[0], c.place)):
			t.Errorf("%s: failed %q, want one failure naming %s", c.name, failed, c.place)
		case c.place != "":
			t.Logf("lone-CR probe finding: %s", failed[0])
		}
	}
}

// TestIdentifierStopScanSetsAsideOneRequestsSpelling holds the stop scan's spelled set-aside
// (identifierSeedLine.Spelling) to the one request whose User-Agent, which names its case, no other
// request sends: that request's access line passes where it writes the protected value's LF
// spelling, and fails where it writes the CR spelling instead (the control), where the tokens stand
// beside the LF spelling and where another request's line writes the LF spelling. The set-aside
// fails by the request's User-Agent where the stack's stderr holds its access line twice, a second
// line that carries its User-Agent, or no line of it (identifierSpelledSeedLines).
func TestIdentifierStopScanSetsAsideOneRequestsSpelling(t *testing.T) {
	tokens := []identifierSideTokenPair{{FieldID: "path:slug", Left: "SPLDOCL", Right: "SPLDOCR"}}
	const lf, cr = "SPLDOCL%0ASPLDOCR.md", "SPLDOCL%0DSPLDOCR.md"
	seed := identifierSeedLine{Role: "H", UserAgent: "l3242-legacy-artifacts-line-feed-spelling-by-name-7", Tokens: tokens, Spelling: lf}
	access := func(ua, slug string) string {
		return `time=2026-12-21T10:00:00.000Z level=INFO msg="dispatch: request" method=GET route=/api/v1/issues/{key}/artifacts/{name} path=/api/v1/issues/K-1/artifacts/` + slug + ` status=404 user_agent=` + ua
	}
	for _, c := range []struct {
		name   string
		lines  []string
		leaks  bool
		unique bool
	}{
		{"the request's LF spelling", []string{access(seed.UserAgent, lf)}, false, true},
		{"control: the request's CR spelling", []string{access(seed.UserAgent, cr)}, true, true},
		{"the tokens beside the LF spelling", []string{access(seed.UserAgent, lf) + " note=SPLDOCR"}, true, true},
		{"another request's LF spelling", []string{access("l3242-legacy-read-8", lf)}, true, false},
		{"control: the request's access line twice", []string{access(seed.UserAgent, lf), access(seed.UserAgent, lf)}, true, false},
		{"a second line carrying the request's User-Agent", []string{access(seed.UserAgent, lf), `time=2026-12-21T10:00:00.001Z level=WARN msg="note" user_agent=` + seed.UserAgent}, false, false},
		{"no line of the request", []string{access("l3242-legacy-read-8", "K-2")}, false, false},
	} {
		findings := identifierStderrLeaks("H", c.lines, tokens, []identifierSeedLine{seed})
		if (len(findings) != 0) != c.leaks {
			t.Errorf("%s: %s, want leaking=%t", c.name, formatLeakFindingsSummary(findings), c.leaks)
		}
		counts, problems := identifierSpelledSeedLines(c.lines, []identifierSeedLine{seed})
		switch {
		case len(counts) != 1:
			t.Errorf("%s: %d count lines, want one", c.name, len(counts))
		case c.unique && len(problems) != 0:
			t.Errorf("%s: %q, want the set-aside to name its one access line", c.name, problems)
		case !c.unique && (len(problems) != 1 || !strings.Contains(problems[0], seed.UserAgent)):
			t.Errorf("%s: %q, want one problem naming %s", c.name, problems, seed.UserAgent)
		case !c.unique:
			t.Logf("set-aside control: %s: %s", c.name, problems[0])
		}
	}
}

// TestIdentifierEnforcementStopScansWholeStderr holds the stop scan to stacks it builds without a
// process: an enforcement build's stop fails on a line logged after every request that holds a
// token a lone-CR request recorded, in its current process or one a relaunch replaced; W's and
// B's stops pass that line; and an ordinary, LF, CRLF or literal-backslash request records nothing.
func TestIdentifierEnforcementStopScansWholeStderr(t *testing.T) {
	jsonBody := func(label string) string {
		raw, err := json.Marshal(map[string]any{"labels": []string{label}})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	const multipart = "multipart/form-data; boundary=B"
	formBody := func(name string) string {
		return "--B\r\nContent-Disposition: form-data; name=\"name\"\r\n\r\n" + name + "\r\n--B--\r\n"
	}
	for _, c := range []struct {
		name string
		req  identifierBuiltRequest
		want bool
	}{
		{"json lone CR", identifierBuiltRequest{Body: jsonBody("STOPA\rSTOPB")}, true},
		{"json lone CR before a stray bracket", identifierBuiltRequest{Body: jsonBody("STOPA\rSTOPB") + "]"}, true},
		{"path lone CR", identifierBuiltRequest{Path: "/api/v1/agents/STOPA%0DSTOPB/interrupts"}, true},
		{"query lone CR", identifierBuiltRequest{Path: "/api/v1/agent-tokens?session=STOPA%0DSTOPB"}, true},
		{"multipart lone CR", identifierBuiltRequest{Headers: http.Header{"Content-Type": {multipart}}, Body: formBody("STOPA\rSTOPB")}, true},
		{"json ordinary", identifierBuiltRequest{Body: jsonBody("STOPA-clean-STOPB")}, false},
		{"json LF", identifierBuiltRequest{Body: jsonBody("STOPA\nSTOPB")}, false},
		{"json CRLF", identifierBuiltRequest{Body: jsonBody("STOPA\r\nSTOPB")}, false},
		{"json literal backslash r", identifierBuiltRequest{Body: jsonBody(`STOPA\rSTOPB`)}, false},
		{"query CRLF", identifierBuiltRequest{Path: "/api/v1/agent-tokens?session=STOPA%0D%0ASTOPB"}, false},
		{"multipart literal backslash r", identifierBuiltRequest{Headers: http.Header{"Content-Type": {multipart}}, Body: formBody(`STOPA\rSTOPB`)}, false},
	} {
		if got := identifierRequestHoldsLoneCR(c.req); got != c.want {
			t.Errorf("%s: identifierRequestHoldsLoneCR=%t, want %t", c.name, got, c.want)
		}
	}

	rig := &identifierSharedRig{}
	rig.protectSent(identifierBuiltRequest{Body: jsonBody("STOPSEEDA\rSTOPSEEDB"),
		SideTokens: []identifierSideTokenPair{{FieldID: "labels[]", Left: "STOPSEEDA", Right: "STOPSEEDB"}}})
	rig.protectSent(identifierBuiltRequest{Body: jsonBody("STOPOKA-clean-STOPOKB"),
		SideTokens: []identifierSideTokenPair{{FieldID: "labels[]", Left: "STOPOKA", Right: "STOPOKB"}}})
	if got := rig.protectedTokens(); len(got) != 1 || got[0].Left != "STOPSEEDA" || got[0].Right != "STOPSEEDB" {
		t.Fatalf("protected tokens %+v, want the lone-CR request's pair alone", got)
	}

	const (
		access   = `time=2026-12-15T10:00:00.000Z level=INFO msg="dispatch: request" method=POST route="POST /api/v1/issues" status=400`
		late     = `time=2026-12-15T10:00:01.000Z level=WARN msg="dispatch outbox: sent batch" label="STOPSEEDA\rSTOPSEEDB"`
		accepted = `time=2026-12-15T10:00:01.000Z level=INFO msg="dispatch: request" caller=STOPOKA-clean-STOPOKB status=201`
	)
	for _, c := range []struct {
		name       string
		role       string
		current    *dispatchProcess
		relaunched []*dispatchProcess
		fails      bool
	}{
		{"H fails on a late line holding a seeded token", "H", identifierExitedProcess(access, late), nil, true},
		{"P fails on a late line holding a seeded token", "P", identifierExitedProcess(access, late), nil, true},
		{"H fails on a relaunched process's line", "H", identifierExitedProcess(access), []*dispatchProcess{identifierExitedProcess(late)}, true},
		{"W passes a late line holding a seeded token", "W", identifierExitedProcess(access, late), nil, false},
		{"B passes a late line holding a seeded token", "B", identifierExitedProcess(access, late), nil, false},
		{"H passes an ordinary form's tokens", "H", identifierExitedProcess(access, accepted), nil, false},
	} {
		if failures := identifierStopFailures(t, c.role, rig, c.current, c.relaunched...); (failures > 0) != c.fails {
			t.Errorf("%s: stop failed %d check(s), want failure=%t", c.name, failures, c.fails)
		}
	}
}

// TestIdentifierStopScanSetsAsideOnlyTheSeedingWritesLine holds the stop scan's one exception
// (identifierStderrLeaks): the access line of a lone-CR probe's own seeding write, named by its
// method, path and User-Agent and logged before the probe, passes holding the probe's token on the
// stack the write ran on; and an enforcement build's stop still fails on a second line holding the
// token, on that line logged twice or after the probe began, on a CR spelling of the token in that
// line, raw or escaped, and on that line in another stack's stderr.
func TestIdentifierStopScanSetsAsideOnlyTheSeedingWritesLine(t *testing.T) {
	const writer = "rq0123456789abcdef"
	tokens := []identifierSideTokenPair{{FieldID: "actor.id", Right: writer}}
	rig := &identifierSharedRig{}
	rig.protectTokens(tokens...)
	rig.setAsideSeedLine(identifierSeedLine{Role: "H", Method: http.MethodPost, Path: "/api/v1/issues/K-1/asks", UserAgent: "ar1-seed-7",
		Before: time.Date(2026, 12, 15, 10, 0, 5, 0, time.UTC), Tokens: tokens})
	access := func(at, caller, userAgent string) string {
		return fmt.Sprintf(`time=%s level=INFO msg="dispatch: request" method=POST route=/api/v1/issues/{key}/asks path=/api/v1/issues/K-1/asks caller_kind=session caller=%s user_agent=%s status=201`, at, caller, userAgent)
	}
	seeding := access("2026-12-15T10:00:00.000Z", writer, "ar1-seed-7")
	for _, c := range []struct {
		name  string
		lines []string
		fails bool
	}{
		{"the seeding write's line alone", []string{seeding}, false},
		{"a second line holding the token", []string{seeding, access("2026-12-15T10:00:01.000Z", writer, "ar1-seed-8")}, true},
		{"the seeding write's line logged twice", []string{seeding, seeding}, true},
		{"the seeding write's line logged after the probe began", []string{access("2026-12-15T10:00:06.000Z", writer, "ar1-seed-7")}, true},
		{"a raw CR spelling in the seeding write's line", []string{access("2026-12-15T10:00:00.000Z", "\r"+writer, "ar1-seed-7")}, true},
		{"a quoted CR spelling in the seeding write's line", []string{access("2026-12-15T10:00:00.000Z", strconv.Quote("\r"+writer), "ar1-seed-7")}, true},
		{"a percent-encoded CR spelling in the seeding write's line", []string{access("2026-12-15T10:00:00.000Z", "%0D"+writer, "ar1-seed-7")}, true},
	} {
		if failures := identifierStopFailures(t, "H", rig, identifierExitedProcess(c.lines...)); (failures > 0) != c.fails {
			t.Errorf("%s: stop failed %d check(s), want failure=%t", c.name, failures, c.fails)
		}
	}
	other := &identifierRoleStack{Role: "H-other", Input: identifierRoleInput{Role: "H"}, Rig: rig, Process: identifierExitedProcess(seeding)}
	if failures := identifierRunSoftly(t, func(tb testing.TB) { other.stop(tb) }); failures == 0 {
		t.Error("another stack's stop must scan the seeding write's line as any line")
	}
}

// identifierExitedProcess is a Dispatch process that has exited after writing lines, for a stop
// control that runs no binary.
func identifierExitedProcess(lines ...string) *dispatchProcess {
	done := make(chan struct{})
	close(done)
	output := &cmdtest.LockedBuffer{}
	for _, line := range lines {
		fmt.Fprintln(output, line)
	}
	return &dispatchProcess{Process: &cmdtest.Process{Output: output, Exited: done}}
}

// identifierStopFailures stops a stack of role whose current process is current and whose
// relaunches replaced relaunched, under rig's protected tokens, and answers how many checks its
// stop failed.
func identifierStopFailures(t testing.TB, role string, rig *identifierSharedRig, current *dispatchProcess, relaunched ...*dispatchProcess) int {
	stack := &identifierRoleStack{Role: role, Input: identifierRoleInput{Role: role}, Rig: rig, Process: current, relaunched: relaunched}
	return identifierRunSoftly(t, func(tb testing.TB) { stack.stop(tb) })
}

// holdIdleDuties holds, on one connection the stacks of s's database share, the lease of each idle
// duty but those driven names (identifierIdleDutiesBut), until the last of them stops. A stack
// whose database another stack already holds them on must name the same driven duties. Where a
// holder holds only identifierFillDuty from before s's launch (holdFillBeforeLaunch), it takes them
// on that holder.
func (s *identifierRoleStack) holdIdleDuties(t *testing.T, driven ...string) {
	t.Helper()
	held, err := identifierIdleDutiesBut(driven)
	if err != nil {
		t.Fatalf("%s idle duties: %v", s.Role, err)
	}
	s.Rig.dutyMu.Lock()
	defer s.Rig.dutyMu.Unlock()
	if s.Rig.dutyHolders == nil {
		s.Rig.dutyHolders = map[string]*identifierDutyHolder{}
	}
	holder := s.Rig.dutyHolders[s.DatabaseURL]
	if holder != nil && holder.users > 0 {
		if !slices.Equal(holder.held, held) {
			t.Fatalf("%s would hold the idle duties %v of a database its other stacks hold %v of", s.Role, held, holder.held)
		}
		holder.users++
		s.dutyLeaseConn = holder.conn
		t.Logf("role %s shares idle duty lease holder_backend_pid=%d", s.Role, holder.conn.PgConn().PID())
		t.Cleanup(func() { s.releaseIdleDuties(t) })
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var conn *pgx.Conn
	if holder != nil {
		conn = holder.conn
	} else {
		conn, err = pgx.Connect(ctx, s.DatabaseURL)
		if err != nil {
			t.Fatalf("%s open background duty lease holder: %v", s.Role, err)
		}
		holder = &identifierDutyHolder{conn: conn}
		defer func() {
			if holder.users == 0 {
				_ = conn.Close(context.Background())
			}
		}()
	}
	// duty.Exclusive uses this two-key session lock on both W and B/H.
	// Holding the real lease also waits for any boot pass to release it.
	// Holding settlement-resumption keeps un-armed doc_settlements_pending rows
	// (such as RebuildDocument's recordLatestEditSource, docs/rebuild.go:299 on W)
	// from waking on the 1-minute resumption timer inside a later case window.
	// The block-index object pass periodically gives older fixture rows their graph nodes and
	// tuples. Its real lease waits out an active pass and keeps that unrelated writer outside
	// every request window, as block_index_lease_test.go does for measured process windows.
	// The reference forms drain, every 30 s, indexes each document a seed wrote by SQL, which the
	// version's triggers leave owed (the rebuild builder's), so it would index one side's seed before
	// its window and the other's inside it; held, each seed stays owed until its own request.
	for _, name := range held {
		if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1, hashtext($2))`, int32(0x4C4F4F50), name); err != nil {
			t.Fatalf("%s hold duty %s: %v", s.Role, name, err)
		}
		t.Logf("role %s idle duty lease held: duty=%s holder_backend_pid=%d", s.Role, name, conn.PgConn().PID())
	}
	s.dutyLeaseConn = conn
	holder.users, holder.held = 1, held
	s.Rig.dutyHolders[s.DatabaseURL] = holder
	t.Cleanup(func() { s.releaseIdleDuties(t) })
}

// releaseIdleDuties gives back s's share of the hold of its database's idle duties, closing the
// holder once no stack shares it. The last stack to give it back, while the hold of
// search-term-stats still stands, first fails t naming each refresh of a project the stacks of the
// database deferred a related check of that wrote since (takeDeferredWrites), read on the holder's
// own connection; an earlier release names none, since the database's other stacks still read the
// deferred checks.
func (s *identifierRoleStack) releaseIdleDuties(t interface{ Errorf(string, ...any) }) {
	s.Rig.dutyMu.Lock()
	defer s.Rig.dutyMu.Unlock()
	if s.dutyLeaseConn == nil {
		return
	}
	holder := s.Rig.dutyHolders[s.DatabaseURL]
	if holder.users == 1 {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		writes, err := s.takeDeferredWrites(ctx, s.dutyLeaseConn)
		cancel()
		if err != nil {
			t.Errorf("%s release of the idle duties: %v", s.Role, err)
		}
		for _, write := range writes {
			t.Errorf("%s release of the idle duties: %s", s.Role, write)
		}
	}
	holder.users--
	if holder.users == 0 {
		_ = holder.conn.Close(context.Background())
		delete(s.Rig.dutyHolders, s.DatabaseURL)
	}
	s.dutyLeaseConn = nil
}

func (s *identifierRoleStack) awaitGitHubStartReading(t *testing.T) {
	t.Helper()
	testwait.Until(t, s.Role+" start rate reading to finish", func() (string, bool) {
		listed := slices.ContainsFunc(s.Probes.GitHubCalls(), func(call githubProxyCall) bool {
			return call.Method == http.MethodGet && call.Path == "/app/installations" && call.Status == http.StatusNotFound
		})
		logged := strings.Contains(s.Process.Output.String(), `"msg":"github_rate_reading"`)
		return fmt.Sprintf("GET /app/installations 404 listed=%t, rate reading logged=%t", listed, logged), listed && logged
	})
	var hasRateLimits bool
	if err := s.Pool.QueryRow(context.Background(), `SELECT to_regclass('public.github_rate_limits') IS NOT NULL`).Scan(&hasRateLimits); err != nil {
		t.Fatalf("%s check github_rate_limits table: %v", s.Role, err)
	}
	if hasRateLimits {
		var holds int
		if err := s.Pool.QueryRow(context.Background(), `SELECT count(*) FROM github_rate_limits WHERE scope = 'app' AND until > now()`).Scan(&holds); err != nil {
			t.Fatalf("%s read App hold after start reading: %v", s.Role, err)
		}
		if holds != 0 {
			t.Fatalf("%s start rate reading left %d live App holds", s.Role, holds)
		}
	}
	t.Logf("role %s App group start reading finished: GET /app/installations status=404 live_app_holds=0 next_reading=10m", s.Role)
}

// cmd/listener unconditionally publishes a listener_ready wake report on
// notifications.legion.wake at boot and every listenerReadyInterval (5m;
// cmd/listener/wake.go:51 at W, :29 at B and H; listener/main.go:2381 at W, :1587 at B and H).
const idRefListenerReadyInterval = 5 * time.Minute

func latestListenerReadyLog(log string) (count int, lastAt time.Time) {
	for line := range strings.SplitSeq(log, "\n") {
		if !strings.Contains(line, "legion wake report published") && !strings.Contains(line, "legion wake report was already stored") {
			continue
		}
		if !strings.Contains(line, `"kind":"listener_ready"`) && !strings.Contains(line, "kind=listener_ready") {
			continue
		}
		count++
		if strings.HasPrefix(strings.TrimSpace(line), "{") {
			var rec struct {
				Time string `json:"time"`
			}
			if err := json.Unmarshal([]byte(line), &rec); err == nil && rec.Time != "" {
				if parsed, err := time.Parse(time.RFC3339Nano, rec.Time); err == nil {
					lastAt = parsed
				}
			}
		} else if fields := parseSlogTextLine(line); fields["time"] != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, fields["time"]); err == nil {
				lastAt = parsed
			}
		}
	}
	return count, lastAt
}

func (s *identifierRoleStack) awaitListenerReadyReport(t *testing.T) {
	t.Helper()
	if !s.runsListener() {
		return
	}
	var count int
	var at time.Time
	testwait.Until(t, s.Role+" native listener to publish its initial listener_ready wake report", func() (int, bool) {
		count, at = latestListenerReadyLog(s.Listener.Output.String())
		return count, count > 0
	})
	if at.IsZero() {
		at = time.Now()
	}
	s.listenerReadyMu.Lock()
	s.listenerReadyCount = count
	s.listenerReadyAt = at
	s.listenerReadyMu.Unlock()
}

func (h *identifierRefusalsHarness) startGitHubEntryStack(t *testing.T, id string, input identifierRoleInput, testHook bool) *identifierRoleStack {
	t.Helper()
	started := time.Now()
	s := h.startEntryStack(t, input, identifierStackOptions{GitHub: true, DisableNATS: testHook})
	s.githubWindowStart = started
	t.Cleanup(func() {
		elapsed := time.Since(started)
		t.Logf("App entry group %s role=%s elapsed=%s window=10m", id, s.Role, elapsed.Round(time.Millisecond))
		if elapsed >= 10*time.Minute {
			t.Errorf("App entry group %s role=%s outlasted its rate-reading window: %s", id, s.Role, elapsed)
		}
	})
	return s
}

// startEntryStack starts a stack of the role input names for one entry's warning-build or
// refusal-build, as every stack starts (startIdentifierRoleStackWith), on a database of its own, and
// stops it as t ends.
func (h *identifierRefusalsHarness) startEntryStack(t *testing.T, input identifierRoleInput, opts identifierStackOptions) *identifierRoleStack {
	t.Helper()
	// W's database must outlive its entry process: later W-to-H callbacks bind
	// source columns through a read-only pool, never by restarting W.
	opts.DatabaseURL = storetest.Empty(h.ownerT(t))
	s := startIdentifierRoleStackWith(t, input.Role, input, h.Rig, opts)
	t.Cleanup(func() { s.stop(t) })
	return s
}

func startIdentifierGitHubStandIn(t *testing.T, probes *identifierExternalProbes) string {
	t.Helper()
	repoBase := "/repos/" + idRefGitHubOwner + "/" + idRefGitHubRepo
	installTokenPath := fmt.Sprintf("/app/installations/%d/access_tokens", idRefGitHubInstallationID)
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		request := captureIdentifierHTTPRequest(r)
		// r.RequestURI is the line as sent, under the stand-in's own path, which each stand-in draws
		// anew; the comparison holds the request as GitHub names it.
		request.RequestURI = githubtest.Path(request.RequestURI)
		probes.GitHubRequests.Add(1)

		status := http.StatusOK
		switch {
		case r.Method == http.MethodGet && r.URL.Path == repoBase+"/installation":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":%d,"app_slug":"idref-e2e","permissions":{"contents":"read","actions":"read","checks":"read","pull_requests":"read","metadata":"read"}}`, idRefGitHubInstallationID)
		case r.Method == http.MethodPost && r.URL.Path == installTokenPath:
			status = http.StatusCreated
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"token":"ghs_idref","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case r.Method == http.MethodGet && r.URL.Path == repoBase:
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":101,"full_name":%q,"default_branch":%q,"private":false}`, idRefGitHubFullRepo, idRefGitHubBranch)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, repoBase+"/commits/") && strings.HasSuffix(r.URL.Path, "/pulls"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, repoBase+"/commits/") && strings.HasSuffix(r.URL.Path, "/check-runs"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"total_count":0,"check_runs":[]}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, repoBase+"/commits/"):
			ref := strings.TrimPrefix(r.URL.Path, repoBase+"/commits/")
			sha := ref
			if ref == idRefGitHubBranch {
				sha = idRefGitHubCommit
			}
			if sha == idRefGitHubCommit || sha == idRefGitHubRollbackCommit || idRefFullCommitRe.MatchString(sha) {
				if strings.Contains(r.Header.Get("Accept"), "vnd.github.sha") {
					w.Header().Set("Content-Type", "text/plain")
					_, _ = io.WriteString(w, sha)
				} else {
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"sha":%q}`, sha)
				}
			} else {
				status = http.StatusNotFound
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			}
		case r.Method == http.MethodGet && (r.URL.Path == repoBase+"/branches/"+idRefGitHubBranch || r.URL.Path == repoBase+"/git/ref/heads/"+idRefGitHubBranch):
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"name":%q,"ref":"refs/heads/%s","object":{"sha":%q,"type":"commit"},"commit":{"sha":%q}}`, idRefGitHubBranch, idRefGitHubBranch, idRefGitHubCommit, idRefGitHubCommit)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, repoBase+"/contents/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"type":"file","encoding":"base64","content":"","sha":%q,"path":%q}`, idRefGitHubCommit, strings.TrimPrefix(r.URL.Path, repoBase+"/contents/"))
		default:
			status = http.StatusNotFound
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
		probes.recordGitHubCall(githubProxyCall{
			Method:     r.Method,
			Path:       r.URL.Path,
			BodySHA256: request.BodySHA256,
			Status:     status,
			Request:    identifierEffectRequest(request),
		})
	}})
}

func verifyDispatchProcessHealth(t *testing.T, role string, proc *dispatchProcess, wantCommit string) dispatchHealthzSnapshot {
	t.Helper()
	resp, err := http.Get(proc.url("/healthz"))
	if err != nil {
		t.Fatalf("%s GET /healthz: %v", role, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s read /healthz: %v", role, err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s /healthz status=%d body=%s", role, resp.StatusCode, string(body))
	}
	snap, err := parseDispatchHealthz(body)
	if err != nil {
		t.Fatalf("%s parse /healthz: %v (body=%s)", role, err, string(body))
	}
	if !snap.OK || !snap.DB || !snap.IdempotencyKeys {
		t.Fatalf("%s /healthz not healthy: %+v", role, snap)
	}
	if snap.Commit != wantCommit {
		t.Fatalf("%s /healthz commit=%q, want %q", role, snap.Commit, wantCommit)
	}
	return snap
}

func startTLSFrontDoor(t *testing.T, cert tls.Certificate, backend *url.URL) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}, Timeout: 10 * time.Second}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(backend)
			pr.Out.Host = pr.In.Host
			pr.Out.Header.Set("X-Forwarded-Proto", "https")
		},
		Transport: &http.Transport{DialContext: dialer.DialContext, DisableCompression: true},
	}
	srv := &http.Server{
		Handler:           proxy,
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}},
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() { _ = srv.ServeTLS(ln, "", "") }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

func newFrontDoorClient(t *testing.T, pool *x509.CertPool, frontDoor string, jar http.CookieJar) *http.Client {
	t.Helper()
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	tr := &http.Transport{
		TLSClientConfig:    &tls.Config{RootCAs: pool},
		DisableCompression: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if host, port, err := net.SplitHostPort(addr); err == nil && port == "443" && strings.EqualFold(host, idRefCanonicalHost) {
				addr = frontDoor
			}
			return dialer.DialContext(ctx, network, addr)
		},
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{
		Jar:           jar,
		Transport:     tr,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (s *identifierRoleStack) signInAndMintTokens(t *testing.T) identifierCredentials {
	t.Helper()
	identifierInventoryPhase(t, "sign-in")
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	browser := newFrontDoorClient(t, s.Rig.pool, s.FrontDoor, jar)
	startResp := testwait.Until(t, s.Role+" /auth/start to answer other than 503", func() (httpAnswer, bool) {
		answer := doHTTPRequest(t, browser, http.MethodGet, idRefCanonicalOrigin+"/auth/start", "", http.Header{"User-Agent": {"idref-signin"}}, "")
		return answer, answer.status != http.StatusServiceUnavailable
	})
	if startResp.status != http.StatusFound {
		t.Fatalf("%s /auth/start status=%d body=%s", s.Role, startResp.status, string(startResp.body))
	}
	authz := doHTTPRequest(t, browser, http.MethodGet, startResp.header.Get("Location"), "", http.Header{"User-Agent": {"idref-signin"}}, "")
	if authz.status != http.StatusFound {
		t.Fatalf("%s issuer authorize status=%d body=%s", s.Role, authz.status, string(authz.body))
	}
	cb := doHTTPRequest(t, browser, http.MethodGet, authz.header.Get("Location"), "", http.Header{"User-Agent": {"idref-signin"}}, "")
	var sessionCookie *http.Cookie
	for _, c := range (&http.Response{Header: cb.header}).Cookies() {
		if c.Name == "dsession" && c.Value != "" && c.MaxAge >= 0 {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatalf("%s /auth/callback produced no dsession cookie (status=%d)", s.Role, cb.status)
	}

	mint := func(name string, scopes ...string) httpAnswer {
		h := http.Header{
			"Cookie":     {sessionCookie.Name + "=" + sessionCookie.Value},
			"Origin":     {idRefCanonicalOrigin},
			"User-Agent": {"idref-mint-" + strings.TrimPrefix(name, "idref-")},
		}
		body, err := json.Marshal(map[string]any{"name": name, "scopes": scopes})
		if err != nil {
			t.Fatal(err)
		}
		return doHTTPRequest(t, s.DirectHTTP, http.MethodPost, s.Process.url("/api/v1/me/agent-tokens"), idRefCanonicalHost, h, string(body))
	}
	minted := func(name string, ans httpAnswer) string {
		if problem := identifierMintProblem(s.Role, name, ans.status, ans.body); problem != "" {
			t.Fatal(problem)
		}
		var out struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(ans.body, &out); err != nil || out.Token == "" {
			t.Fatalf("%s decode minted token %s: err=%v body=%s", s.Role, name, err, string(ans.body))
		}
		s.noteTokenExpiry(t, name, out.Token)
		return out.Token
	}
	mintPersonal := func(scope string) string { return minted("idref-"+scope, mint("idref-"+scope, scope)) }
	creds := identifierCredentials{
		PersonCookie:        sessionCookie,
		PersonalPersonToken: mintPersonal("person"),
		PersonalReadToken:   mintPersonal("read"),
	}
	creds.PersonalSettingsToken = minted("idref-settings", mint("idref-settings", identifierSettingsTokenScopes(s.Input.Role)...))
	return creds
}

// identifierSettingsTokenScopes is the scope set idref-settings is minted with on the build role
// runs (identifierRoleInput.Role). The warning release and production mode's two historical seeds
// (W 6cece6d2 and b5d25026, neither holding 05bd599272) know no settings scope: their mint refuses
// the word 400 TOKEN_SCOPES_INPUT (tokenWords and tokenScopes, api/agent_tokens.go:273,293-296 at W),
// so their token holds person alone, which their settings writes ask for. Every other build the
// harness runs, B, H, P and the rehearsal's head, takes the word (tokenWords,
// api/agent_tokens.go:340 at B d00d0711) and holds person and settings, so a refusal of it there
// fails the stack's setup (identifierMintProblem).
func identifierSettingsTokenScopes(role string) []string {
	switch role {
	case "W", "HISTORICAL-WARNING-SEED", "HISTORICAL-BASE-SEED":
		return []string{model.ScopePerson}
	}
	return []string{model.ScopePerson, model.ScopeSettings}
}

// identifierMintProblem is what fails a stack's setup when its mint of fixture token name did not
// answer 201: the stack, the route, the status and the code the answer names; "" for a 201.
func identifierMintProblem(role, name string, status int, body []byte) string {
	if status == http.StatusCreated {
		return ""
	}
	var refused struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &refused)
	return fmt.Sprintf("%s mint of personal token %s: POST /api/v1/me/agent-tokens answered %d %s (body sha256=%s)",
		role, name, status, refused.Code, sha256HexString(string(body)))
}

// TestIdentifierSettingsTokenHoldsTheSettingsScopeOnEachBuildThatKnowsIt holds idref-settings'
// scopes to the build each role runs (identifierSettingsTokenScopes), and a refusal of them to a
// setup failure that names the stack, the route, the status and the code: on H, which knows the
// settings scope, a 400 TOKEN_SCOPES_INPUT fails, with no fallback to person alone.
func TestIdentifierSettingsTokenHoldsTheSettingsScopeOnEachBuildThatKnowsIt(t *testing.T) {
	t.Parallel()
	for role, want := range map[string][]string{
		"W": {"person"}, "HISTORICAL-WARNING-SEED": {"person"}, "HISTORICAL-BASE-SEED": {"person"},
		"B": {"person", "settings"}, "H": {"person", "settings"}, "P": {"person", "settings"}, identifierRehearsalRole: {"person", "settings"},
	} {
		if got := identifierSettingsTokenScopes(role); !slices.Equal(got, want) {
			t.Errorf("role %s mints idref-settings with %v, want %v", role, got, want)
		}
	}
	refusal := []byte(`{"code":"TOKEN_SCOPES_INPUT","error":"\"settings\" is no scope this deployment knows"}`)
	problem := identifierMintProblem("H", "idref-settings", http.StatusBadRequest, refusal)
	for _, part := range []string{"H mint of personal token idref-settings", "POST /api/v1/me/agent-tokens", "400", "TOKEN_SCOPES_INPUT"} {
		if !strings.Contains(problem, part) {
			t.Errorf("an H stack's refused settings mint must fail naming %q: %q", part, problem)
		}
	}
	if problem := identifierMintProblem("H", "idref-settings", http.StatusCreated, []byte(`{"token":"dsp_x"}`)); problem != "" {
		t.Errorf("a minted token is no problem: %q", problem)
	}
}

// identifierStackMints is, by stack and fixture token name, the SHA-256 of each secret the stack
// minted under that name, the token_hash its row holds (agentTokenInsert): on a database W seeded
// before H upgraded it, a fixture name has W's row and H's, and only the hash tells a stack's own.
var identifierStackMints = struct {
	mu     sync.Mutex
	hashes map[*identifierRoleStack]map[string][][]byte
}{hashes: map[*identifierRoleStack]map[string][][]byte{}}

// noteTokenExpiry notes the expires_at the row of the fixture token name s just minted with secret
// holds (identifierTokenExpiries), by which the comparison binds the Dispatch-Token-Expires header
// each answer to a request carrying the token names. A row with no expires_at is W's, whose token
// tables have no such column, and notes nothing.
func (s *identifierRoleStack) noteTokenExpiry(t *testing.T, name, secret string) {
	t.Helper()
	sum := sha256.Sum256([]byte(secret))
	identifierStackMints.mu.Lock()
	byName := identifierStackMints.hashes[s]
	if byName == nil {
		byName = map[string][][]byte{}
		identifierStackMints.hashes[s] = byName
	}
	byName[name] = append(byName[name], sum[:])
	hashes := slices.Clone(byName[name])
	identifierStackMints.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	expires, err := identifierMintedTokenExpiry(ctx, s.Pool, name, hashes)
	if err != nil {
		t.Fatalf("%s read the expiry of fixture token %s: %v", s.Role, name, err)
	}
	if expires == nil {
		return
	}
	at, err := time.Parse(time.RFC3339Nano, *expires)
	if err != nil {
		t.Fatalf("%s fixture token %s expires_at %q: %v", s.Role, name, *expires, err)
	}
	identifierTokenExpiries.note(at, s.Role, name)
}

// identifierMintedTokenExpiry is the expires_at, as JSON text, of the one row of the person's
// fixture token name whose token_hash is one of hashes, the secrets a stack minted under that name;
// nil where its table has no such column. Any count of rows other than one fails naming it: a
// stack that minted the name twice holds two.
func identifierMintedTokenExpiry(ctx context.Context, db r4FactReader, name string, hashes [][]byte) (*string, error) {
	rows, err := db.Query(ctx, `
		SELECT `+actRowTokenExpiryColumn+` FROM agent_tokens t WHERE owner = $1 AND name = $2 AND token_hash = ANY($3::bytea[])
		UNION ALL
		SELECT `+actRowTokenExpiryColumn+` FROM agent_read_tokens t WHERE owner = $1 AND name = $2 AND token_hash = ANY($3::bytea[])`,
		idRefPersonEmail, name, hashes)
	if err != nil {
		return nil, err
	}
	expiries, err := pgx.CollectRows(rows, pgx.RowTo[*string])
	if err != nil {
		return nil, err
	}
	if len(expiries) != 1 {
		return nil, fmt.Errorf("%d rows among the %d tokens this stack minted under that name; want one row", len(expiries), len(hashes))
	}
	return expiries[0], nil
}

// identifierGateTokenExpiry is the Dispatch-Token-Expires that the limited-token gate names on
// each answer to a request presenting authorization, read from db, the database of the server the
// request is sent to: the expires_at of the personal token its bearer is, where that token's row in
// agent_tokens or agent_read_tokens is neither revoked nor expired, written as nameTokenExpiry
// writes it, in RFC 3339 in UTC with every fractional digit (api/agent_tokens.go:579-583 at B
// ccd91893 and H). The bearer is read as auth.BearerToken reads it (auth/agent_token.go:40-50 at
// H). It is empty for every other request, which the gate resolves to no personal token: one that
// presents no bearer (a cookie, a broker token's DPoP, no credential), and one whose bearer no such
// row holds (the shared agent token, a revoked, expired or unknown token). W's token tables hold
// no expires_at (actRowTokenExpiryColumn) and W names no expiry, so on W's database it is empty.
func identifierGateTokenExpiry(ctx context.Context, db r4FactReader, authorization string) (string, error) {
	bearer, ok := strings.CutPrefix(strings.TrimSpace(authorization), "Bearer ")
	if !ok || bearer == "" {
		return "", nil
	}
	if db == nil {
		return "", errors.New("no database holds the presented token's row")
	}
	hash := sha256.Sum256([]byte(bearer))
	rows, err := db.Query(ctx, `
		SELECT expiry FROM (
			SELECT (`+actRowTokenExpiryColumn+`)::timestamptz AS expiry, revoked_at FROM agent_tokens t WHERE token_hash = $1
			UNION ALL
			SELECT (`+actRowTokenExpiryColumn+`)::timestamptz, revoked_at FROM agent_read_tokens t WHERE token_hash = $1
		) token WHERE revoked_at IS NULL AND expiry > now()`, hash[:])
	if err != nil {
		return "", err
	}
	expiries, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		return "", err
	}
	switch len(expiries) {
	case 0:
		return "", nil
	case 1:
		return expiries[0].UTC().Format(time.RFC3339Nano), nil
	}
	return "", fmt.Errorf("%d live token rows hold the bearer's hash; want at most one", len(expiries))
}

// gateTokenExpiry is identifierGateTokenExpiry on s's database, failing t by name where the read
// fails.
func (s *identifierRoleStack) gateTokenExpiry(t *testing.T, authorization string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	expires, err := identifierGateTokenExpiry(ctx, s.Pool, authorization)
	if err != nil {
		t.Fatalf("%s: read the expiry of the personal token a request presents: %v", s.Role, err)
	}
	return expires
}

// presentedToken is the personal token req presents to s, by the Authorization sendBuiltWitnessed
// sends (famKeyedBuiltAuthorization), as s's database holds its row (identifierGateTokenExpiry); a
// read that fails, or a stack with no database to read, leaves why in Unread.
func (s *identifierRoleStack) presentedToken(req identifierBuiltRequest) identifierSentToken {
	var db r4FactReader
	if s.Pool != nil {
		db = s.Pool
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	expires, err := identifierGateTokenExpiry(ctx, db, famKeyedBuiltAuthorization(s, req))
	if err != nil {
		return identifierSentToken{Unread: err.Error()}
	}
	return identifierSentToken{Expires: expires}
}

// TestIdentifierFixtureTokenExpiryReadsTheStacksOwnMint holds the expiry a stack notes to the row
// of the token it minted (identifierMintedTokenExpiry) on a database W seeded before H upgraded
// it, where each fixture name has W's row and H's in agent_tokens and in agent_read_tokens: H's
// own hash reads H's row alone. A name the stack minted twice, and a hash no row holds, fail by
// name, as the read by name alone would have found two rows.
func TestIdentifierFixtureTokenExpiryReadsTheStacksOwnMint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	hash := func(secret string) []byte {
		sum := sha256.Sum256([]byte(secret))
		return sum[:]
	}
	hExpires := time.Date(2099, 1, 2, 3, 4, 5, 123456000, time.UTC)
	for table, scope := range map[string]string{"agent_tokens": "person", "agent_read_tokens": "read"} {
		for _, row := range []struct {
			secret  string
			expires any
		}{{"w-" + table, nil}, {"h-" + table, hExpires}} {
			if _, err := database.Pool.Exec(ctx, `insert into `+table+` (owner, name, token_hash, prefix, scopes, expires_at)
				values ($1, 'idref-fixture', $2, $3, array[$4::text], coalesce($5::timestamptz, now() + interval '90 days'))`,
				idRefPersonEmail, hash(row.secret), row.secret, scope, row.expires); err != nil {
				t.Fatalf("seed %s's %s row: %v", row.secret, table, err)
			}
		}
		var byName int
		if err := database.Pool.QueryRow(ctx, `select count(*) from `+table+` where owner = $1 and name = 'idref-fixture'`, idRefPersonEmail).Scan(&byName); err != nil || byName != 2 {
			t.Fatalf("the upgraded database must hold W's row and H's of one name in %s: %d, %v", table, byName, err)
		}
	}
	for _, table := range []string{"agent_tokens", "agent_read_tokens"} {
		expires, err := identifierMintedTokenExpiry(ctx, database.Pool, "idref-fixture", [][]byte{hash("h-" + table)})
		if err != nil || expires == nil {
			t.Fatalf("H's own %s row must give its expiry: %v, %v", table, expires, err)
		}
		if at, err := time.Parse(time.RFC3339Nano, *expires); err != nil || !at.Equal(hExpires) {
			t.Fatalf("H's own %s row's expiry is %s, want %s: %v", table, *expires, hExpires.Format(time.RFC3339Nano), err)
		}
	}
	for _, c := range []struct {
		name, want string
		hashes     [][]byte
	}{
		{"a-name-the-stack-minted-twice", "2 rows among the 2 tokens", [][]byte{hash("h-agent_tokens"), hash("h-agent_read_tokens")}},
		{"a-hash-no-row-holds", "0 rows among the 1 tokens", [][]byte{hash("never-minted")}},
	} {
		_, err := identifierMintedTokenExpiry(ctx, database.Pool, "idref-fixture", c.hashes)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s must fail naming %q: %v", c.name, c.want, err)
		}
		t.Logf("must-fail control %s: %v", c.name, err)
	}
}

// TestIdentifierGateTokenExpiryReadsThePresentedTokensOwnRow holds the expiry the head's refusal is
// predicted to name, and the one a sent request records (identifierGateTokenExpiry), to the row of
// the token the request presents: a live personal or read token's expires_at, with every fractional
// digit and none past the last that is not zero, and nothing for a revoked, expired or unknown
// bearer, a DPoP token, no Authorization at all, or a token row of W's, whose tables hold no
// expires_at. A bearer with no database to read fails naming it.
func TestIdentifierGateTokenExpiryReadsThePresentedTokensOwnRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	future := time.Date(2099, 1, 2, 3, 4, 5, 123450000, time.UTC)
	for _, row := range []struct {
		table, secret, scope string
		expires              any
		revoked              bool
	}{
		{"agent_tokens", "dsp_live-person", "person", future, false},
		{"agent_read_tokens", "dsp_live-read", "read", future.Add(time.Second), false},
		{"agent_tokens", "dsp_revoked", "person", future, true},
		{"agent_tokens", "dsp_expired", "person", time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC), false},
	} {
		hash := sha256.Sum256([]byte(row.secret))
		if _, err := database.Pool.Exec(ctx, `insert into `+row.table+` (owner, name, token_hash, prefix, scopes, expires_at, revoked_at)
			values ($1, $2, $3, $2, array[$4::text], $5::timestamptz, case when $6::boolean then now() end)`,
			idRefPersonEmail, row.secret, hash[:], row.scope, row.expires, row.revoked); err != nil {
			t.Fatalf("seed %s's %s row: %v", row.secret, row.table, err)
		}
	}
	for _, c := range []struct{ name, authorization, want string }{
		{"a-live-personal-token", "Bearer dsp_live-person", "2099-01-02T03:04:05.12345Z"},
		{"a-live-read-token", "Bearer dsp_live-read", "2099-01-02T03:04:06.12345Z"},
		{"a-revoked-token", "Bearer dsp_revoked", ""},
		{"an-expired-token", "Bearer dsp_expired", ""},
		{"an-unknown-bearer", "Bearer dsp_never-minted", ""},
		{"a-dpop-token", "DPoP dsp_live-person", ""},
		{"no-authorization", "", ""},
	} {
		got, err := identifierGateTokenExpiry(ctx, database.Pool, c.authorization)
		if err != nil || got != c.want {
			t.Errorf("%s: expiry %q, want %q: %v", c.name, got, c.want, err)
		}
	}
	wPool, err := pgxpool.New(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the W-shaped database: %v", err)
	}
	t.Cleanup(wPool.Close)
	wHash := sha256.Sum256([]byte("dsp_w-person"))
	for _, statement := range []string{
		`create table agent_tokens (token_hash bytea not null unique, revoked_at timestamptz)`,
		`create table agent_read_tokens (token_hash bytea not null unique, revoked_at timestamptz)`,
	} {
		if _, err := wPool.Exec(ctx, statement); err != nil {
			t.Fatalf("make W's token tables: %v", err)
		}
	}
	if _, err := wPool.Exec(ctx, `insert into agent_tokens (token_hash) values ($1)`, wHash[:]); err != nil {
		t.Fatalf("seed W's token row: %v", err)
	}
	if got, err := identifierGateTokenExpiry(ctx, wPool, "Bearer dsp_w-person"); err != nil || got != "" {
		t.Errorf("a token row of W's: expiry %q, want none: %v", got, err)
	}
	if _, err := identifierGateTokenExpiry(ctx, nil, "Bearer dsp_live-person"); err == nil || !strings.Contains(err.Error(), "no database") {
		t.Errorf("a bearer with no database to read must fail naming it: %v", err)
	}
}

// ensureSeedProject creates the project key on s, after the delivery rank cutover where s's build
// makes one (identifierAwaitRankCutover): the create then stores the cutover's one_board_order and
// starts the project's revision row at 1, and the cutover appends no project.updated to the
// project, which WB-17 binds a B project's rank_revision 1 to. On a stack whose Dispatch runs
// without NATS, which runs no outbox, it waits for the cutover alone, not for its events'
// publication.
func (s *identifierRoleStack) ensureSeedProject(t *testing.T, key string) {
	t.Helper()
	if err := identifierAwaitRankCutover(context.Background(), s.Pool, r4PreparedWait, !s.natsDisabled); err != nil {
		t.Fatalf("%s seed project %s: %v", s.Role, key, err)
	}
	h := s.credentialHeaders(t, credPersonalPerson, http.MethodPost, "/api/v1/projects")
	h.Set("User-Agent", s.nextUserAgent("seed-project-"+s.Role))
	body, _ := json.Marshal(map[string]any{
		"key":              key,
		"name":             "Identifier Refusals Seed",
		"default_assignee": idRefPersonEmail,
		"actor":            map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	ans := doHTTPRequest(t, s.DirectHTTP, http.MethodPost, s.Process.url("/api/v1/projects"), idRefCanonicalHost, h, string(body))
	if ans.status != http.StatusCreated && ans.status != http.StatusConflict {
		t.Fatalf("%s seed project %s: status=%d body=%s", s.Role, key, ans.status, string(ans.body))
	}
}

// identifierAwaitRankCutover waits, on a database whose build makes the delivery rank cutover (its
// migration, r4RankCutoverMigration, applied), until the cutover is made and, where published is
// set, its own events are published (r4RankCutoverEventPending, as r4PreparedAwaitRankCutover reads
// it), asking every 200 ms, and fails after bound naming what the cutover still owes. A build
// without the migration, W's, makes no cutover and is not waited for. A Dispatch process with NATS
// disabled starts an outbox that only relays delivery intents and has no publisher (startOutbox,
// cmd/dispatch/startup_outbox.go:33-34 and :52-63 at B d00d0711 and H), so nothing publishes the
// cutover's events on its database, and a wait for that process reads the cutover's check alone
// (published false, r4RankCutoverCheckPending).
func identifierAwaitRankCutover(ctx context.Context, q r4FactReader, bound time.Duration, published bool) error {
	var cuts bool
	if err := q.QueryRow(ctx, `select exists (select 1 from schema_migrations where version = $1)`, r4RankCutoverMigration).Scan(&cuts); err != nil {
		return fmt.Errorf("read whether the delivery rank cutover's migration is applied: %w", err)
	}
	if !cuts {
		return nil
	}
	pending := r4RankCutoverCheckPending
	if published {
		pending = r4RankCutoverEventPending
	}
	deadline := time.NewTimer(bound)
	defer deadline.Stop()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		owed, err := pending(ctx, q)
		if err != nil {
			return err
		}
		if owed == "" {
			return nil
		}
		select {
		case <-deadline.C:
			return fmt.Errorf("waited %s for the delivery rank cutover before the create; it still owes: %s", bound, owed)
		case <-tick.C:
		}
	}
}

// TestIdentifierAwaitRankCutoverWaitsForTheCutover holds the wait a seed project's create takes
// (identifierAwaitRankCutover) to its behaviour: on a database whose cutover never comes it fails
// after its bound, naming the cutover it waited for, for a stack with NATS and one without alike;
// once the cutover has run, while it waits, it returns; with the cutover made and its event
// unpublished, a stack with NATS fails naming the event and one without returns, since no outbox
// runs there to publish it; on a database without the cutover's migration, as W's, it returns at
// once although nothing is cut over.
func TestIdentifierAwaitRankCutoverWaitsForTheCutover(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	for _, published := range []bool{true, false} {
		err := identifierAwaitRankCutover(ctx, database.Pool, time.Second, published)
		if err == nil || !strings.Contains(err.Error(), "waited 1s for the delivery rank cutover") || !strings.Contains(err.Error(), "the delivery rank cutover is not made") {
			t.Errorf("published=%v: a cutover that never comes must fail the wait, named: %v", published, err)
		}
	}
	waited := make(chan error, 1)
	go func() { waited <- identifierAwaitRankCutover(ctx, database.Pool, time.Minute, true) }()
	if _, err := database.Pool.Exec(ctx, `alter table project_rank_orders alter column rank_order set default 'one_board_order'`); err != nil {
		t.Fatalf("make the cutover: %v", err)
	}
	if err := testwait.Receive(t, "the wait's end once the cutover has run", waited); err != nil {
		t.Errorf("once the cutover has run the wait must return: %v", err)
	}
	var event int64
	if err := database.Pool.QueryRow(ctx, `
		with project as (insert into projects (key, name, default_assignee) values ('CUTEV', 'CUTEV', 'alice') returning key),
		ranked as (insert into project_rank_orders (project_key) select key from project)
		insert into events (project_key, seq, type, actor, payload, notify)
		select key, 1, 'project.updated', '{"kind":"system","id":"delivery-rank-cutover"}', '{}', true from project
		returning id`).Scan(&event); err != nil {
		t.Fatalf("seed the cutover's unpublished event: %v", err)
	}
	if err := identifierAwaitRankCutover(ctx, database.Pool, time.Second, true); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("events the outbox has not published: %d project.updated", event)) {
		t.Errorf("a stack with NATS must wait for the cutover's event, and fail naming it: %v", err)
	}
	if err := identifierAwaitRankCutover(ctx, database.Pool, time.Second, false); err != nil {
		t.Errorf("a stack without NATS, which runs no outbox, must not wait for the cutover's event: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		alter table project_rank_orders alter column rank_order drop default;
		delete from schema_migrations where version = `+strconv.Itoa(r4RankCutoverMigration)); err != nil {
		t.Fatalf("take the cutover and its migration away: %v", err)
	}
	if err := identifierAwaitRankCutover(ctx, database.Pool, time.Second, true); err != nil {
		t.Errorf("a build without the cutover's migration must not be waited for: %v", err)
	}
}

// identifierListenerRegistrations is when a stack last registered each of its fixture sessions on
// its listener: the sessions its start registers (ensureListenerSession), which no case owns.
type identifierListenerRegistrations map[string]time.Time

// renewal is each fixture session a case's settle registers again: every one, whatever its age. A
// session reads live only within session.LiveWindow of its last registration, and past
// session.GoneHorizon its listener's reaper deletes it, so a fixture session registered once stands
// in a state its stack's age sets, which differs between the builds a case compares. Registered
// again seconds before each request, it stands live on every build, and owes no reap.
func (r identifierListenerRegistrations) renewal() []string {
	return slices.Sorted(maps.Keys(r))
}

// ensureListenerSession registers sessionID on this stack's native listener as one of its fixture
// sessions (registerListenerSession), unless the stack has registered it already.
func (s *identifierRoleStack) ensureListenerSession(t *testing.T, sessionID string) {
	t.Helper()
	if s == nil || s.Listener == nil || sessionID == "" {
		return
	}
	s.listenerSessionsMu.Lock()
	_, registered := s.listenerSessions[sessionID]
	s.listenerSessionsMu.Unlock()
	if !registered {
		s.registerListenerSession(t, sessionID)
	}
}

// renewFixtureSessions registers each of the stack's fixture sessions again (renewal) and records
// when the last registration was listed.
func (s *identifierRoleStack) renewFixtureSessions(t *testing.T) {
	t.Helper()
	if s == nil || s.Listener == nil {
		return
	}
	s.listenerSessionsMu.Lock()
	ids := s.listenerSessions.renewal()
	s.listenerSessionsMu.Unlock()
	for _, id := range ids {
		s.registerListenerSession(t, id)
	}
	s.listenerSessionsMu.Lock()
	s.fixtureRenewedAt = time.Now()
	s.listenerSessionsMu.Unlock()
}

// logFixtureSessions logs, on the line prefixed "fixture-sessions:", the state of each fixture
// session of the stack just before req is sent: its label, its state as the listener lists it and
// the age bucket of its last registration (identifierRegistrationAgeBucket), so one case of each
// family shows whether W, B and H met the same state. A listing that fails is logged as such.
func (s *identifierRoleStack) logFixtureSessions(t *testing.T, req identifierBuiltRequest) {
	t.Helper()
	if s.Listener == nil {
		return
	}
	s.listenerSessionsMu.Lock()
	regs := maps.Clone(s.listenerSessions)
	s.listenerSessionsMu.Unlock()
	states := map[string]string{}
	listing := "listed"
	list := doHTTPRequest(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/sessions"), "", http.Header{"Authorization": {"Bearer " + idRefListenerAPIToken}}, "")
	sessions, err := parseNativeListenerSessions(list.body)
	if list.status != http.StatusOK || err != nil {
		listing = fmt.Sprintf("unlisted (status=%d)", list.status)
	}
	for _, sess := range sessions {
		states[sess.SessionID] = sess.State
	}
	now := time.Now()
	parts := make([]string, 0, len(regs))
	for _, id := range slices.Sorted(maps.Keys(regs)) {
		state := states[id]
		if state == "" {
			state = "absent"
		}
		parts = append(parts, fmt.Sprintf("%s state=%s registered=%s", identifierFixtureSessionLabel(id), state, identifierRegistrationAgeBucket(now.Sub(regs[id]))))
	}
	t.Logf("fixture-sessions: role=%s method=%s listing=%s %s", s.Role, req.Method, listing, strings.Join(parts, " "))
}

// identifierFixtureSessionLabel names a fixture session in the fixture-sessions log line.
func identifierFixtureSessionLabel(id string) string {
	switch id {
	case idRefSharedAgentSess:
		return "shared-agent"
	case idRefBrokerSession:
		return "broker"
	}
	return "other"
}

// registerListenerSession registers sessionID on this stack's native listener directly (bypassing
// ListenerProxy so probes stay zero), waits until GET /v1/sessions lists it, and records it as a
// fixture session registered then.
func (s *identifierRoleStack) registerListenerSession(t *testing.T, sessionID string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"session_id":      sessionID,
		"dir":             "/work/idref",
		"title":           "idref-listener-session",
		"topics":          []string{},
		"self_subscribed": true,
		"delivery": map[string]any{
			"consumer": true,
			"epoch":    "idref",
		},
	})
	if err != nil {
		t.Fatalf("%s marshal listener subscribe for %s: %v", s.Role, sessionID, err)
	}
	h := http.Header{
		"Authorization": {"Bearer " + idRefListenerAPIToken},
		"Content-Type":  {"application/json"},
	}
	ans := doHTTPRequest(t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/interests/subscribe"), "", h, string(body))
	if ans.status != http.StatusOK {
		t.Fatalf("%s register listener session %s: status=%d body=%s", s.Role, sessionID, ans.status, string(ans.body))
	}
	registered := time.Now()

	testwait.Until(t, fmt.Sprintf("%s listener to list session %s", s.Role, sessionID), func() (string, bool) {
		list := doHTTPRequest(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/sessions"), "", http.Header{"Authorization": {"Bearer " + idRefListenerAPIToken}}, "")
		if list.status == http.StatusOK {
			if sessions, parseErr := parseNativeListenerSessions(list.body); parseErr == nil {
				for _, sess := range sessions {
					if sess.SessionID == sessionID {
						return "", true
					}
				}
			}
		}
		return fmt.Sprintf("status=%d body=%s", list.status, string(list.body)), false
	})
	s.listenerSessionsMu.Lock()
	if s.listenerSessions == nil {
		s.listenerSessions = identifierListenerRegistrations{}
	}
	s.listenerSessions[sessionID] = registered
	s.listenerSessionsMu.Unlock()
}

// quiesce is quiesceFor the window of identifierWindowSpanBound it readies, where it readies one.
func (s *identifierRoleStack) quiesce(t *testing.T, label string) {
	t.Helper()
	s.quiesceFor(t, label, identifierWindowSpanBound)
}

// quiesceFor, in a settle that readies a window, first waits for the refreshes earlier related
// checks may have started (awaitEarlierTermStats). It then gives every project of the stack's
// database its meaning vector partition (settlePartitions), registers the stack's fixture sessions
// again (renewFixtureSessions) and waits up to 20s for background outbox publishing and delivery
// retries on this stack to settle before taking an effect snapshot or cross-build comparison read,
// and then for every reap the listener's session reaper owes within identifierSessionReapLead
// (awaitSessionReaps) and, in a settle that readies a window, every takeover record write its
// kept-role sweep owes within the lead its place gives it (awaitTakeoverWrites), reading the reaper
// again after each takeover wait, which can bring a reap within the reaper's lead, and settling the
// rest again after such a wait (identifierQuiesceSteps). It waits out a listener_ready report, a
// document compaction and the relay viewer's confirmation lapse due within the lead its place gives
// it (settleReadyLead): the bound of the window it readies, bound, plus identifierReadyLeadMargin,
// and none inside a window on its database, where it is the settle that closes the window or one
// inside it. No columns are excluded from table fingerprints; if background work stays busy past
// the deadline, the case fails naming exactly what remained busy. It waits for no pass of the
// suggestion outcome sweep, so a settle that closes a window lets none in: the window's hold keeps
// every pass out (openWindow). It logs how long each of those phases took on one line prefixed
// "quiesce-phases:", with its lead and each settle's time beside what it waited on
// (identifierSettleWaits), so the phase a long settle sits in is read from the log.
func (s *identifierRoleStack) quiesceFor(t *testing.T, label string, bound time.Duration) {
	t.Helper()
	identifierInventoryPhase(t, "")
	if s == nil || s.Pool == nil || s.stopped {
		return
	}
	readyLead := s.settleReadyLead(bound)
	phases := newIdentifierPhases()
	defer func() {
		t.Logf("quiesce-phases: role=%s case=%s label=%q ready_lead=%s %s", s.Role, t.Name(), label, readyLead, phases)
	}()
	held, written := s.quiesceSteps(t, label, readyLead, phases).run(readyLead)
	phases.note("reaps", fmt.Sprintf("held=%d", held))
	phases.note("takeovers", fmt.Sprintf("held=%d", written))
}

// quiesceSteps is quiesceFor's steps on s for the settle labelled label with readyLead, each
// noting on phases how long it took (identifierQuiesceSteps).
func (s *identifierRoleStack) quiesceSteps(t *testing.T, label string, readyLead time.Duration, phases *identifierPhases) identifierQuiesceSteps {
	at := time.Now()
	kept := &identifierKeptCountsSettle{}
	return identifierQuiesceSteps{
		earlier: func() {
			err := s.awaitEarlierTermStats(t.Name(), t.Logf, label)
			at = phases.since("term_stats", at)
			if err != nil {
				t.Fatalf("%s quiesce (%s): %v", s.Role, label, err)
			}
		},
		settle: func() {
			partitions, err := s.settlePartitions(context.Background())
			at = phases.since("partitions", at)
			s.logPartitionSettle(t, label, partitions)
			if err != nil {
				t.Fatalf("%s quiesce (%s): %v", s.Role, label, err)
			}
			s.renewFixtureSessions(t)
			at = phases.since("renewal", at)
			settled := identifierSettleWaits{}
			err = s.quiesceResult(context.Background(), label, false, readyLead, settled, kept, false, nil)
			at = phases.since("settle", at)
			phases.note("settle", settled.String()+" "+kept.String())
			if err != nil {
				t.Fatal(err)
			}
		},
		reaps: func() int {
			reaped := s.awaitSessionReaps(t, label)
			at = phases.since("reaps", at)
			return reaped
		},
		sweeps: func() int {
			swept := s.awaitTakeoverWrites(t, label, readyLead)
			at = phases.since("takeovers", at)
			return swept
		},
		resettle: func() {
			resettled := identifierSettleWaits{}
			err := s.quiesceResult(context.Background(), label, false, readyLead, resettled, kept, false, nil)
			phases.since("resettle", at)
			phases.note("resettle", resettled.String()+" "+kept.String())
			if err != nil {
				t.Fatal(err)
			}
		},
	}
}

// identifierQuiesceSteps are the steps of quiesceFor, which run runs in their order. In a settle
// that readies a window (readyLead above 0) the wait for the refreshes earlier related checks may
// have started (earlier) comes first: it can hold up to identifierTermStatsBound, and each step
// after it reads what comes due within its lead from its own reading, which a long wait after
// them would leave behind as the window opens. Then come the settle, the waits for the reaper and
// the kept-role sweep (identifierAwaitReapsAndSweeps), and the settle again where either held.
type identifierQuiesceSteps struct {
	earlier, settle, resettle func()
	reaps, sweeps             func() int
}

// run runs q's steps for a settle with readyLead, and answers what the reaper's and the sweep's
// waits held.
func (q identifierQuiesceSteps) run(readyLead time.Duration) (reaped, swept int) {
	if readyLead > 0 {
		q.earlier()
	}
	q.settle()
	reaped, swept = identifierAwaitReapsAndSweeps(q.reaps, q.sweeps)
	if reaped+swept > 0 {
		q.resettle()
	}
	return reaped, swept
}

// identifierAwaitReapsAndSweeps runs a settle's wait for the session reaper and then its wait for
// the kept-role sweep, again for as long as the sweep's wait held a record: a takeover wait can
// last past the reaper's lead, which brings another reap within it. It answers what each wait held
// in all.
func identifierAwaitReapsAndSweeps(reaps, sweeps func() int) (reaped, swept int) {
	for {
		reaped += reaps()
		held := sweeps()
		swept += held
		if held == 0 {
			return reaped, swept
		}
	}
}

// identifierPhases is how long each phase of one settle, seed or send took, which its caller logs on
// one line, so the phase a case's long wait sits in is read from the run's log.
type identifierPhases struct {
	began time.Time
	order []string
	took  map[string]time.Duration
	notes map[string]string
}

func newIdentifierPhases() *identifierPhases {
	return &identifierPhases{began: time.Now(), took: map[string]time.Duration{}, notes: map[string]string{}}
}

// since adds the time from start until now to the phase name and answers now, from which the next
// phase is timed.
func (p *identifierPhases) since(name string, start time.Time) time.Time {
	now := time.Now()
	if _, timed := p.took[name]; !timed {
		p.order = append(p.order, name)
	}
	p.took[name] += now.Sub(start)
	return now
}

// note is what the phase name waited on, logged beside its time.
func (p *identifierPhases) note(name, what string) {
	p.notes[name] = what
}

// String is each phase as name=time, or name=time[what it waited on], in the order first timed,
// then the time no phase holds as other= and the whole time as total=.
func (p *identifierPhases) String() string {
	total := time.Since(p.began)
	rest := total
	parts := make([]string, 0, len(p.order)+2)
	for _, name := range p.order {
		part := name + "=" + p.took[name].Round(time.Millisecond).String()
		if what := p.notes[name]; what != "" {
			part += "[" + what + "]"
		}
		parts = append(parts, part)
		rest -= p.took[name]
	}
	parts = append(parts, "other="+rest.Round(time.Millisecond).String(), "total="+total.Round(time.Millisecond).String())
	return strings.Join(parts, " ")
}

// settlePartitions is the partition step of the settle before a window on the stack's database
// (identifierAwaitPartitions): it reads every project's meaning vector partition from the catalog,
// runs the product's own partition step once where a project lacks one (ensurePartitions), and
// reads again until none does. A settle that runs inside an open window, the capture's inside a
// case's own window or a case's settle after its request, finds every partition attached by the
// settle before that window, since nothing in such a window creates a project before it, and so
// runs no step there. A stack with no database to read is left to quiesceResult, which names it.
func (s *identifierRoleStack) settlePartitions(ctx context.Context) (identifierPartitionSettle, error) {
	if s == nil || s.Pool == nil || s.stopped {
		return identifierPartitionSettle{}, nil
	}
	return identifierAwaitPartitions(ctx, func(ctx context.Context) (map[string]identifierProjectPartition, error) {
		return readProjectPartitions(ctx, s.Pool)
	}, s.ensurePartitions, identifierPartitionBound)
}

// ensurePartitions runs store.EnsureMeaningVectorPartitions, the partition step
// RunMeaningVectorIndexBuild runs at the start of each pass (api/meaning_vectors_indexes.go:25),
// once on the stack's database through a store of its own, which it closes again. For each project
// without its partition the step creates the table, adds its check constraint, moves the project's
// rows out of meaning_vectors_default, queuing their owners' repairs, and attaches the table, in one
// transaction (store/meaning_vectors_partitions.go:16-116); the settle refuses a project with such
// rows before the step runs (identifierAwaitPartitions). The HNSW index builds are the pass's next
// step, BuildMeaningVectorIndexes (api/meaning_vectors_indexes.go:28), which this does not run.
// The step this binary holds is the one B's process runs: the store package, the function
// meaning_vectors_partition_name (migration 20261212052520:29-32) and go.mod are byte for byte the
// same at B ccd91893 and H.
func (s *identifierRoleStack) ensurePartitions(ctx context.Context) error {
	opened, err := store.Open(ctx, s.DatabaseURL)
	if err != nil {
		return err
	}
	defer opened.Pool.Close()
	return opened.EnsureMeaningVectorPartitions(ctx)
}

// logPartitionSettle logs one settle's partition step as one line naming the stack's role, the
// case and how long the step took, so each case's wait for its partitions is measured.
func (s *identifierRoleStack) logPartitionSettle(t testing.TB, label string, settle identifierPartitionSettle) {
	t.Logf("partition settle role=%s case=%s label=%q missing=%d step_ran=%t waited=%s",
		s.Role, t.Name(), label, settle.Missing, settle.Ensured, settle.Waited.Round(time.Millisecond))
}

// identifierReadyLeadMargin is how much past the bound of the window it readies a settle's lead
// reaches: between the settle's last reading of what comes due and the window's start, from which
// its bound counts (identifierWindowReadiness), lie the rest of that settle and the hold's taking.
const identifierReadyLeadMargin = 10 * time.Second

// identifierSettleReadyLead is the readyLead of a settle (quiesceResult) by its place: one that
// readies a window bounded at bound waits out the listener's next listener_ready report, a document
// compaction and the relay viewer's confirmation lapse due within that bound plus
// identifierReadyLeadMargin, so none comes due inside a window that keeps its bound; one inside a
// window on its database (inWindow), the settle that closes it or one nested in it, waits out none,
// since a wait there could only bring what it waits for into that window, whose own readying settle
// waited out whatever was due within it. A report that lands inside a request capture's or an R4
// window anyway still fails it (identifierListenerReadyInWindow).
func identifierSettleReadyLead(inWindow bool, bound time.Duration) time.Duration {
	if inWindow {
		return 0
	}
	return bound + identifierReadyLeadMargin
}

// settleReadyLead is the readyLead of a settle on s that readies a window bounded at bound
// (identifierSettleReadyLead). The settle is inside a window where one is open on its database
// (windowOpenOnDatabase), and also where a window's hold of the suggestion outcome sweep is taken
// there (identifierSweepHeld) before that window's opening snapshot: the window's span counts from
// the hold's taking, and its opener settled with the whole lead before it took the hold
// (identifierWindowReadiness), having first released a hold of its own (openWindowWithin).
func (s *identifierRoleStack) settleReadyLead(bound time.Duration) time.Duration {
	return identifierSettleReadyLead(s.windowOpenOnDatabase() || identifierSweepHeld(s.DatabaseURL), bound)
}

// identifierListenerReadyOwed is how far off the listener's next listener_ready report is, due
// idRefListenerReadyInterval after its last at lastReady, as a settle with readyLead reads it at
// now, and whether the settle waits it out: owed where it is due within readyLead. A settle with
// no lead, or a listener that has logged no report, owes none.
func identifierListenerReadyOwed(lastReady, now time.Time, readyLead time.Duration) (time.Duration, bool) {
	if readyLead <= 0 || lastReady.IsZero() {
		return 0, false
	}
	until := lastReady.Add(idRefListenerReadyInterval).Sub(now)
	return until, until <= readyLead
}

// runsListener reports whether s runs a listener of its own. That listener publishes its
// listener_ready reports and its wakes on the stack's stream whether or not Dispatch has NATS
// (natsDisabled), so every wait for what it publishes asks this.
func (s *identifierRoleStack) runsListener() bool {
	return s != nil && s.Listener != nil
}

// listenerReadyDue is a settle's reading at now of s's next listener_ready report: how far off it
// is (identifierListenerReadyOwed), the last report it counts from and how many s's listener has
// logged, both kept on s, and whether a settle with readyLead waits it out. A stack that runs no
// listener, or a settle with no lead, owes none.
func (s *identifierRoleStack) listenerReadyDue(now time.Time, readyLead time.Duration) (until time.Duration, readyAt time.Time, count int, owed bool) {
	if !s.runsListener() || readyLead <= 0 {
		return 0, time.Time{}, 0, false
	}
	s.listenerReadyMu.Lock()
	if logged, at := latestListenerReadyLog(s.Listener.Output.String()); logged > s.listenerReadyCount {
		s.listenerReadyCount = logged
		if !at.IsZero() {
			s.listenerReadyAt = at
		} else {
			s.listenerReadyAt = now
		}
	}
	readyAt, count = s.listenerReadyAt, s.listenerReadyCount
	s.listenerReadyMu.Unlock()
	until, owed = identifierListenerReadyOwed(readyAt, now, readyLead)
	return until, readyAt, count, owed
}

// identifierListenerReadyInWindow is the failure of a window across which role's listener logged
// listener_ready reports, opened of them as the window opened and closed as it closed, nil where it
// logged none: the listener publishes them on its own schedule (cmd/listener/wake.go
// startListenerReadyReports) and no request causes one.
func identifierListenerReadyInWindow(role string, opened, closed int) error {
	if closed == opened {
		return nil
	}
	return fmt.Errorf("%s listener logged %d listener_ready reports inside the window", role, closed-opened)
}

// identifierSessionReapLead bounds what follows a wait for the session reaper before a case's
// second snapshot: the settle that runs again after the wait (quiesce, a listener_ready heartbeat it
// waits out, a caller's own settle steps) and the case's own request.
const identifierSessionReapLead = 2 * time.Minute

type identifierSessionWindows struct{ horizon, reapInterval time.Duration }

// reapBound is how long a session may stay owed from the read that first found it owed: the lead,
// within which its record reaches the gone horizon, two reaper passes past that, and a margin.
func (w identifierSessionWindows) reapBound() time.Duration {
	return identifierSessionReapLead + 2*w.reapInterval + 30*time.Second
}

// identifierOwedReaps is each session a wait for the reaper holds owed, by the moment a read first
// found it owed. Each is bounded from that moment and not from the wait's start: sessions
// registered minutes apart come within the lead minutes apart, and the wait reads the next of them
// owed only once the reaps before it are made, so a run of them outlasts one session's bound while
// the reaper takes each on time.
type identifierOwedReaps map[string]time.Time

// hold holds each session of owed it does not hold yet, as found owed at now, and answers how many
// it newly holds.
func (o identifierOwedReaps) hold(owed map[string]bool, now time.Time) int {
	added := 0
	for id := range owed {
		if _, held := o[id]; !held {
			o[id] = now
			added++
		}
	}
	return added
}

// longest is the session held longest and how long it has been held at now, "" while none is.
func (o identifierOwedReaps) longest(now time.Time) (id string, held time.Duration) {
	for each, since := range o {
		if waited := now.Sub(since); id == "" || waited > held {
			id, held = each, waited
		}
	}
	return id, held
}

// identifierSessionReapReading is what one read of a session found: whether the session bucket
// holds its record and when that record was last written (zero for a record that holds no time),
// and whether its consumer stands on the stream.
type identifierSessionReapReading struct {
	record    bool
	updatedAt time.Time
	consumer  bool
}

// identifierSessionReapOwed decides whether the listener's session reaper owes a session a reap that
// can publish the session's resume floor within lead of now. The reaper deletes the record of a
// session past the gone horizon and then its consumer, and that delete records the consumer's floor
// on notifications.envoy.resume.<session id> before it removes the consumer (session.ReapSessions,
// cmd/listener's sessionDelivery.deleteConsumer, bus.SessionConsumers.Delete):
//   - a record within lead of the horizon, past it or undated is owed: the next pass takes it;
//   - a gone record whose consumer stands is owed: the delete that records the floor is under way;
//   - a gone record whose consumer is gone is settled: the floor was stored before the consumer went.
func identifierSessionReapOwed(r identifierSessionReapReading, now time.Time, horizon, lead time.Duration) bool {
	if !r.record {
		return r.consumer
	}
	return r.updatedAt.IsZero() || now.Sub(r.updatedAt) >= horizon-lead
}

// awaitSessionReaps waits until the session reaper of the stack's listener owes no reap within
// identifierSessionReapLead (identifierSessionReapOwed). A session registered once and never
// refreshed, as each session a case registers is but the replier a reply case registers again
// before each of its ordinary replies, reaches the listener's gone horizon that long after it
// registered, and its reap publishes on the stack's notification stream although no request made
// it. Each owed session is waited for until it registered again, or until its record and its
// consumer are both gone, for at most the stack's reapBound from the read that first found it owed
// (identifierOwedReaps). It answers how many owed sessions it held, none where it did not wait, so
// the caller settles the stack's other writers again after a wait.
func (s *identifierRoleStack) awaitSessionReaps(t *testing.T, label string) int {
	t.Helper()
	if s.Listener == nil || s.Probes == nil || s.Probes.NATSJetStream == nil {
		return 0
	}
	windows := s.listenerSessionWindows(t)
	owed := identifierOwedReaps{}
	held := owed.hold(s.sessionReapsOwed(t, windows.horizon), time.Now())
	if held == 0 {
		return 0
	}
	testwait.Until(t, label+": the session reaper of "+s.Role+"'s listener to make the reaps it owes", func() (string, bool) {
		kv := s.sessionBucket(t)
		for id := range owed {
			if !identifierSessionReapOwed(s.readSessionReap(t, kv, id), time.Now(), windows.horizon, identifierSessionReapLead) {
				delete(owed, id)
			}
		}
		if len(owed) == 0 {
			if held += owed.hold(s.sessionReapsOwed(t, windows.horizon), time.Now()); len(owed) == 0 {
				return "no reap owed", true
			}
		}
		if id, held := owed.longest(time.Now()); held > windows.reapBound() {
			t.Fatalf("%s: %s's listener still owes session %s a reap %s after a read first found it owed, two reaper passes past the lead (%+v)",
				label, s.Role, id, held.Round(time.Second), s.readSessionReap(t, kv, id))
		}
		return fmt.Sprintf("%d reap(s) owed", len(owed)), false
	})
	return held
}

// listenerSessionWindows is the gone horizon and the reaper's interval the stack's listener runs
// with, as it logs them at its start.
func (s *identifierRoleStack) listenerSessionWindows(t *testing.T) identifierSessionWindows {
	t.Helper()
	s.sessionWindowsMu.Lock()
	defer s.sessionWindowsMu.Unlock()
	if s.sessionWindows.horizon > 0 {
		return s.sessionWindows
	}
	for line := range strings.Lines(s.Listener.Output.Lines("gone_horizon")) {
		line = strings.TrimSpace(line)
		fields := parseSlogTextLine(line)
		if strings.HasPrefix(line, "{") {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) != nil {
				continue
			}
			fields = map[string]string{}
			for key, value := range record {
				if text, ok := value.(string); ok {
					fields[key] = text
				}
			}
		}
		horizon, horizonErr := time.ParseDuration(fields["gone_horizon"])
		interval, intervalErr := time.ParseDuration(fields["reap_interval"])
		if horizonErr != nil || intervalErr != nil || horizon <= 0 {
			continue
		}
		s.sessionWindows = identifierSessionWindows{horizon: horizon, reapInterval: interval}
		return s.sessionWindows
	}
	t.Fatalf("%s's listener logged no session windows (gone_horizon, reap_interval) at its start", s.Role)
	return identifierSessionWindows{}
}

// sessionReapsOwed is each session the reaper of the stack's listener owes a reap, of those whose
// record the session bucket holds and those whose consumer stands on the stream: a reap whose record
// delete came before this read leaves the consumer until it has recorded the consumer's floor.
func (s *identifierRoleStack) sessionReapsOwed(t *testing.T, horizon time.Duration) map[string]bool {
	t.Helper()
	ids := map[string]bool{}
	kv := s.sessionBucket(t)
	if kv != nil {
		keys, err := kv.Keys()
		if err != nil && !errors.Is(err, natsgo.ErrNoKeysFound) {
			t.Fatalf("list %s's session records: %v", s.Role, err)
		}
		for _, id := range keys {
			ids[id] = true
		}
	}
	for name := range s.Probes.NATSJetStream.ConsumerNames(bus.Stream) {
		if id, ok := identifierSessionOfConsumer(name); ok {
			ids[id] = true
		}
	}
	owed := map[string]bool{}
	now := time.Now()
	for id := range ids {
		if identifierSessionReapOwed(s.readSessionReap(t, kv, id), now, horizon, identifierSessionReapLead) {
			owed[id] = true
		}
	}
	return owed
}

// readSessionReap reads session id's record from kv, the stack's session bucket (nil while it holds
// none), and its consumer from the stream.
func (s *identifierRoleStack) readSessionReap(t *testing.T, kv natsgo.KeyValue, id string) identifierSessionReapReading {
	t.Helper()
	var reading identifierSessionReapReading
	if kv != nil {
		entry, err := kv.Get(id)
		switch {
		case errors.Is(err, natsgo.ErrKeyNotFound):
		case err != nil:
			t.Fatalf("read %s's session record: %v", s.Role, err)
		default:
			var record struct {
				UpdatedAt int64 `json:"updated_at"`
			}
			if err := json.Unmarshal(entry.Value(), &record); err != nil {
				t.Fatalf("decode %s's session record: %v", s.Role, err)
			}
			reading.record = true
			if record.UpdatedAt > 0 {
				reading.updatedAt = time.UnixMilli(record.UpdatedAt)
			}
		}
	}
	if name, ok := bus.SessionConsumerName(id); ok {
		_, err := s.Probes.NATSJetStream.ConsumerInfo(bus.Stream, name)
		switch {
		case errors.Is(err, natsgo.ErrConsumerNotFound):
		case err != nil:
			t.Fatalf("read %s's session consumer: %v", s.Role, err)
		default:
			reading.consumer = true
		}
	}
	return reading
}

// sessionBucket is the session bucket of the stack's listener, nil while it holds none.
func (s *identifierRoleStack) sessionBucket(t *testing.T) natsgo.KeyValue {
	t.Helper()
	kv, err := s.Probes.NATSJetStream.KeyValue(bus.SessionBucket)
	if errors.Is(err, natsgo.ErrBucketNotFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("open %s's session bucket: %v", s.Role, err)
	}
	return kv
}

// identifierTakeoverRecordRefresh is how old a record's last write may be before a pass that changed
// nothing of it writes it again (takeoverRecordRefresh, cmd/listener/role_takeover.go:521 at W, :353
// at B; the pass's settle at :625-631 at W, :380-386 at B).
const identifierTakeoverRecordRefresh = 15 * time.Minute

// identifierTakeoverRecordLife is how long after its claim a takeover record's passes run before the
// first pass that reads to the end of the previous holder's subject finishes it and writes it so
// (takeoverRecordLife = roleKeepWindow = roleholder.KeptRoleWindow, an hour, role_takeover.go:26 and
// roleholder/roleholder.go:40 at both builds; finished at role_takeover.go:614, :799 at W, :369,
// :537 at B). A handover record lives for the stream's retention (role_handover.go:25), so no
// case outlives it.
const identifierTakeoverRecordLife = time.Hour

// identifierTakeoverReading is what one read of a takeover record (bus.TakeoverSubject) or a
// handover record (bus.HandoverSubject) found: the session it takes from or replaces, the claimant
// of a handover record ("" for a takeover record), the record's last write (its stream sequence and
// stored time), the claim's time, where its passes next read the previous session's own agent
// subject from (0 while no pass has found where to start), whether a pass found no floor to start
// from, whether it is finished, and, for a handover record, the last sequence that subject holds (0
// for none).
type identifierTakeoverReading struct {
	subject, previous, successor string
	sequence, next, last         uint64
	written, claimedAt           time.Time
	floorMissed, finished        bool
}

// passed reports whether a handover record owes no copy. A handover pass copies nothing while the
// replaced session reads live; the first pass after that starts past the session's floor, copies
// each unread message to the successor's subject and writes the record with where it stopped, at the
// end of the subject (runTakeoverPass and takeoverStart, cmd/listener/role_takeover.go:606-818 and
// :847 at W, :361-556 and :567 at B; role_handover.go:1-22 and :48-65 at W, :25 at B). So a record has
// passed once it reads past its subject's last message, or once a pass that found no floor has no
// message to start from.
func (r identifierTakeoverReading) passed() bool {
	if r.next == 0 {
		return r.floorMissed && r.last == 0
	}
	return r.next > r.last
}

// nextWrite is the write the record owes next and the moment a pass may make it at the earliest,
// none for a finished record, which no pass runs: a refresh once its last write is
// identifierTakeoverRecordRefresh old; for a handover record that has not passed, the copy once the
// replaced session stops reading live (handoverFence's judge, role_handover.go:357-379 at W,
// :208-225 at B), which is that session's last registration plus the live window
// (contracts.SessionLiveWindow, five minutes at both builds), or at once where the session bucket
// holds no record of it; and for a takeover record, its finish once its life has passed since the
// claim. The first sweep at or after that moment makes it.
func (r identifierTakeoverReading) nextWrite(registration func(session string) identifierSessionReapReading) (kind string, at time.Time, owed bool) {
	if r.finished {
		return "", time.Time{}, false
	}
	kind, at = "refresh", r.written.Add(identifierTakeoverRecordRefresh)
	switch {
	case r.successor != "" && !r.passed():
		var lapse time.Time
		if reg := registration(r.previous); reg.record && !reg.updatedAt.IsZero() {
			lapse = reg.updatedAt.Add(contracts.SessionLiveWindow)
		}
		if lapse.Before(at) {
			kind, at = "copy", lapse
		}
	case r.successor == "" && !r.claimedAt.IsZero():
		if finish := r.claimedAt.Add(identifierTakeoverRecordLife); finish.Before(at) {
			kind, at = "finish", finish
		}
	}
	return kind, at, true
}

// identifierTakeoverReadings reads each takeover and handover record js's notification stream holds,
// with the last sequence of the agent subject of the session each handover record replaces.
func identifierTakeoverReadings(js natsgo.JetStreamContext) ([]identifierTakeoverReading, error) {
	info, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: bus.TakeoverSubjectPrefix + ">"})
	if err != nil {
		return nil, fmt.Errorf("list the takeover subjects: %w", err)
	}
	var readings []identifierTakeoverReading
	for _, subject := range slices.Sorted(maps.Keys(info.State.Subjects)) {
		tokens := strings.Split(subject, ".")
		reading := identifierTakeoverReading{subject: subject, previous: tokens[len(tokens)-2]}
		reading.successor, _ = bus.TakeoverSuccessor(subject)
		stored, err := js.GetLastMsg(bus.Stream, subject)
		if err != nil {
			return nil, fmt.Errorf("read the takeover record %s: %w", subject, err)
		}
		var record bus.TakeoverRecord
		if err := json.Unmarshal(stored.Data, &record); err != nil {
			return nil, fmt.Errorf("decode the takeover record %s: %w", subject, err)
		}
		reading.sequence, reading.written = stored.Sequence, stored.Time
		reading.next, reading.floorMissed, reading.finished = record.Next, record.FloorMissed, record.Finished
		if record.ClaimedAt > 0 {
			reading.claimedAt = time.UnixMilli(record.ClaimedAt)
		}
		if reading.successor != "" {
			last, err := js.GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(reading.previous))
			switch {
			case errors.Is(err, natsgo.ErrMsgNotFound):
			case err != nil:
				return nil, fmt.Errorf("read the end of %s's subject: %w", reading.previous, err)
			default:
				reading.last = last.Sequence
			}
		}
		readings = append(readings, reading)
	}
	return readings, nil
}

// identifierOwedTakeovers is each record a settle holds owed a write, by subject, with the reading
// it was held at, the write it owes and the moment from which it is bounded: the moment that write
// comes due, or the read that first found it owed where that is later.
type identifierOwedTakeovers map[string]identifierOwedTakeover

type identifierOwedTakeover struct {
	reading identifierTakeoverReading
	kind    string
	from    time.Time
}

// hold holds each of readings not held yet whose next write comes due within lead of now, the
// previous session of a handover record read by registration, and answers how many it newly holds.
func (o identifierOwedTakeovers) hold(readings []identifierTakeoverReading, registration func(session string) identifierSessionReapReading, now time.Time, lead time.Duration) int {
	added := 0
	for _, reading := range readings {
		if _, held := o[reading.subject]; held {
			continue
		}
		kind, at, owed := reading.nextWrite(registration)
		if !owed || now.Add(lead).Before(at) {
			continue
		}
		from := now
		if at.After(now) {
			from = at
		}
		o[reading.subject] = identifierOwedTakeover{reading: reading, kind: kind, from: from}
		added++
	}
	return added
}

// release drops each held record that readings find written since it was held, finished, or no
// longer hold.
func (o identifierOwedTakeovers) release(readings []identifierTakeoverReading) {
	read := map[string]identifierTakeoverReading{}
	for _, reading := range readings {
		read[reading.subject] = reading
	}
	for subject, owed := range o {
		if reading, ok := read[subject]; !ok || reading.finished || reading.sequence != owed.reading.sequence {
			delete(o, subject)
		}
	}
}

// identifierTakeoverWriteBound is how long a held record may stay owed from its from: one sweep
// interval for the first sweep after the write comes due, which the sweep just before may have found
// too early, one more for a handover pass that found no floor and leaves its start to the next, and
// a margin.
const identifierTakeoverWriteBound = 2*identifierKeptRoleSweepInterval + 30*time.Second

// overdue names the first held record still owed identifierTakeoverWriteBound after its from, nil
// while none is.
func (o identifierOwedTakeovers) overdue(now time.Time) error {
	for _, subject := range slices.Sorted(maps.Keys(o)) {
		owed := o[subject]
		if now.Sub(owed.from) <= identifierTakeoverWriteBound {
			continue
		}
		r := owed.reading
		return fmt.Errorf("the takeover record %s still owes its %s %s after it came due at %s (%s: two kept-role sweeps of %s, cmd/listener/wake.go:164 at W, :85 at B, and a margin): its last write is sequence %d at %s, and it reads %s's subject from %d (floor_missed=%t) while that subject's last message is %d",
			subject, owed.kind, now.Sub(owed.from).Round(time.Second), owed.from.Format(time.RFC3339), identifierTakeoverWriteBound, identifierKeptRoleSweepInterval,
			r.sequence, r.written.Format(time.RFC3339), r.previous, r.next, r.floorMissed, r.last)
	}
	return nil
}

// moved is a held record readings find written since it was held, the first by subject, and
// whether there is one: a write made while a settle waited, which only the sweep makes then.
func (o identifierOwedTakeovers) moved(readings []identifierTakeoverReading) (identifierTakeoverReading, bool) {
	for _, reading := range readings {
		if owed, held := o[reading.subject]; held && reading.sequence != owed.reading.sequence {
			return reading, true
		}
	}
	return identifierTakeoverReading{}, false
}

// identifierSweepWriteSlack is how far from one of its ticks a write of the kept-role sweep may land
// either way: a pass starts at its tick and writes each record it changes within a few seconds, and
// the tick a settle keeps is the stored time of one such write, which lags its own tick as much.
// Twice it and a window's ready lead stay far below identifierKeptRoleSweepInterval, so a settle
// meets at most one tick within its lead.
const identifierSweepWriteSlack = 15 * time.Second

// identifierSweepTicks is the tick of one listener process's kept-role sweep. The sweep runs every
// identifierKeptRoleSweepInterval at a fixed phase of the epoch (startSweep and untilPhase,
// cmd/listener/main.go:2481-2510 at W, :1662-1686 at B d00d0711 and H), so the stored time of one
// write it made fixes every tick of that process (t0), learned from that write's record; the phase
// is drawn from the host name of the process (sweepPhaseSeed, :2526-2531 at W, :1694-1699 at B and
// H), so a new process is learned again.
type identifierSweepTicks struct {
	t0      time.Time
	learned string
}

func (k identifierSweepTicks) known() bool { return !k.t0.IsZero() }

// next is the first tick whose span, identifierSweepWriteSlack either way, has not ended at now.
func (k identifierSweepTicks) next(now time.Time) time.Time {
	since := now.Sub(k.t0) - identifierSweepWriteSlack
	ticks := since / identifierKeptRoleSweepInterval
	if since > 0 && since%identifierKeptRoleSweepInterval != 0 {
		ticks++
	}
	return k.t0.Add(ticks * identifierKeptRoleSweepInterval)
}

// identifierTickWrite is a record's write owed at a tick, and whether it came due before the tick's
// span opens, so that tick is sure to make it; one due inside the span may fall to the next tick.
type identifierTickWrite struct {
	reading identifierTakeoverReading
	kind    string
	sure    bool
}

// identifierTickWrites is the next tick of ticks after now and the writes owed by it, by subject,
// when its span opens within lead of now and some record's next write comes due by it; none
// otherwise, so a tick with no write due, or one beyond the lead, holds no window.
func identifierTickWrites(ticks identifierSweepTicks, readings []identifierTakeoverReading, registration func(session string) identifierSessionReapReading, now time.Time, lead time.Duration) (time.Time, map[string]identifierTickWrite) {
	tick := ticks.next(now)
	if tick.Add(-identifierSweepWriteSlack).After(now.Add(lead)) {
		return tick, nil
	}
	due := map[string]identifierTickWrite{}
	for _, reading := range readings {
		kind, at, owed := reading.nextWrite(registration)
		if !owed || at.After(tick) {
			continue
		}
		due[reading.subject] = identifierTickWrite{reading: reading, kind: kind, sure: !at.After(tick.Add(-identifierSweepWriteSlack))}
	}
	return tick, due
}

// identifierTickLanded judges readings at now against the writes due at tick: each due record
// written since must have been written within the tick's span, and once that span has ended each
// write sure to be due must have landed. It answers whether the tick's writes have landed, every
// due one written or the span ended, or names the first that broke its tick: an off-phase write, or
// a late tick or a write that did not come at its tick.
func identifierTickLanded(ticks identifierSweepTicks, tick time.Time, due map[string]identifierTickWrite, readings []identifierTakeoverReading, now time.Time) (bool, error) {
	read := map[string]identifierTakeoverReading{}
	for _, reading := range readings {
		read[reading.subject] = reading
	}
	ended := now.After(tick.Add(identifierSweepWriteSlack))
	written := 0
	for _, subject := range slices.Sorted(maps.Keys(due)) {
		owed := due[subject]
		reading, ok := read[subject]
		switch {
		case !ok:
			written++
		case reading.sequence != owed.reading.sequence:
			if d := reading.written.Sub(tick); d < -identifierSweepWriteSlack || d > identifierSweepWriteSlack {
				return false, fmt.Errorf("the takeover record %s was written at %s, off the kept-role sweep's tick at %s (within %s either way) that the listener's first sweep write, on %s at %s, fixes every %s",
					subject, reading.written.Format(time.RFC3339Nano), tick.Format(time.RFC3339), identifierSweepWriteSlack, ticks.learned, ticks.t0.Format(time.RFC3339Nano), identifierKeptRoleSweepInterval)
			}
			written++
		case ended && owed.sure:
			return false, fmt.Errorf("the takeover record %s owed its %s by the kept-role sweep's tick at %s, whose span ended at %s with no write of it: a late tick, or a write that did not come at its tick (the tick the listener's first sweep write, on %s at %s, fixes every %s); its last write is sequence %d at %s",
				subject, owed.kind, tick.Format(time.RFC3339), tick.Add(identifierSweepWriteSlack).Format(time.RFC3339), ticks.learned, ticks.t0.Format(time.RFC3339Nano), identifierKeptRoleSweepInterval, reading.sequence, reading.written.Format(time.RFC3339Nano))
		}
	}
	return ended || written == len(due), nil
}

// identifierListenerProcess names one process of a stack's listener: a restart, or a new process,
// is another, whose sweep tick is learned again.
type identifierListenerProcess struct {
	listener *nativeListenerProcess
	pid      int
}

func identifierListenerProcessOf(l *nativeListenerProcess) identifierListenerProcess {
	if l == nil || l.Process == nil || l.Cmd == nil || l.Cmd.Process == nil {
		return identifierListenerProcess{listener: l}
	}
	return identifierListenerProcess{listener: l, pid: l.Cmd.Process.Pid}
}

// identifierWindowMetTick names a window, labelled label and readied at readyAt with bound, that has
// run past its bound by now and met a tick of ticks: the tick's span falls between readyAt and now.
// The settle that readied it held no tick beyond the bound's lead, so only a window that outlasts
// its bound can meet one; nil for any other window, or where the tick is not known.
func identifierWindowMetTick(ticks identifierSweepTicks, label string, readyAt time.Time, bound time.Duration, now time.Time) error {
	if !ticks.known() || now.Sub(readyAt) <= bound {
		return nil
	}
	tick := ticks.next(readyAt)
	if tick.Add(-identifierSweepWriteSlack).After(now) {
		return nil
	}
	return fmt.Errorf("the window %q outlasted its bound %s (span %s from %s) and met the kept-role sweep's tick at %s (within %s either way)",
		label, bound, now.Sub(readyAt).Round(time.Millisecond), readyAt.Format(time.RFC3339Nano), tick.Format(time.RFC3339Nano), identifierSweepWriteSlack)
}

// identifierSweepTickOf is each listener process's sweep tick once a settle has learned it, and
// identifierTakeoverWaited each stack's whole wait for its records' writes (awaitTakeoverWrites),
// which each wait logs, so a run's cost of the wait is read from its log.
var identifierSweepTickOf, identifierTakeoverWaited sync.Map

// awaitTakeoverWrites waits, in a settle that readies a window (readyLead above zero, the bound of
// that window plus identifierReadyLeadMargin), until no takeover or handover record on the stack's
// stream owes a write due within that lead. The listener's kept-role sweep makes each such write on
// the stack's stream although no request made it: a handover's copy of the replaced session's unread
// messages, with the successor's wake, a record's refresh, a takeover record's finish.
//
// Until it knows the tick of the stack's listener process, it holds each record whose write comes
// due within the lead until a read finds it written, for at most identifierTakeoverWriteBound from
// the moment its write came due (identifierOwedTakeovers); the first such write teaches it the tick
// (identifierSweepTicks), which it logs on one line, "sweep-tick:". Once it knows the tick, it waits
// only where the next tick's span opens within the lead and some record's write is due by that
// tick, and only until that tick's writes have landed (identifierTickWrites, identifierTickLanded),
// failing by name a write off the tick, and a late tick or a due write that did not come at it.
//
// A settle inside a window waits for none: a wait there could only bring the write into that window,
// whose readying settle waited out every write due within its lead. That settle fails by name a
// window of the stack's own that has outlasted its bound and met a tick (identifierWindowMetTick).
// A wait logs one line, "takeover-settle:", with the writes it held by kind, the tick it waited for,
// how long it took and the stack's whole wait so far, and it answers how many records it held, so
// the caller settles the stack's other writers again after a wait.
func (s *identifierRoleStack) awaitTakeoverWrites(t *testing.T, label string, readyLead time.Duration) int {
	t.Helper()
	if s.Listener == nil || s.Probes == nil || s.Probes.NATSJetStream == nil {
		return 0
	}
	process := identifierListenerProcessOf(s.Listener)
	var ticks identifierSweepTicks
	if known, ok := identifierSweepTickOf.Load(process); ok {
		ticks = known.(identifierSweepTicks)
	}
	if readyLead <= 0 {
		s.windowMu.Lock()
		window := s.window
		s.windowMu.Unlock()
		if window.open() {
			if err := identifierWindowMetTick(ticks, window.label, window.readyAt, window.bound, time.Now()); err != nil {
				t.Fatalf("%s: %s's listener: %v", label, s.Role, err)
			}
		}
		return 0
	}
	read := func() []identifierTakeoverReading {
		readings, err := identifierTakeoverReadings(s.Probes.NATSJetStream)
		if err != nil {
			t.Fatalf("read %s's takeover records: %v", s.Role, err)
		}
		return readings
	}
	registration := func(session string) identifierSessionReapReading {
		return s.readSessionReap(t, s.sessionBucket(t), session)
	}
	began := time.Now()
	held, kinds, waits := 0, map[string]string{}, []string{}
	if !ticks.known() {
		owed := identifierOwedTakeovers{}
		if added := owed.hold(read(), registration, began, readyLead); added > 0 {
			held += added
			waits = append(waits, "records")
			note := func() {
				for subject, each := range owed {
					kinds[subject] = each.kind
				}
			}
			note()
			testwait.Until(t, label+": the kept-role sweep of "+s.Role+"'s listener to make the takeover record writes it owes", func() (string, bool) {
				readings := read()
				if first, ok := owed.moved(readings); ok {
					ticks = identifierSweepTicks{t0: first.written, learned: first.subject}
					identifierSweepTickOf.Store(process, ticks)
					t.Logf("sweep-tick: role=%s listener_pid=%d t0=%s learned_from=%s", s.Role, process.pid, ticks.t0.Format(time.RFC3339Nano), ticks.learned)
					return "the listener's sweep tick learned", true
				}
				owed.release(readings)
				if len(owed) == 0 {
					held += owed.hold(readings, registration, time.Now(), readyLead)
					note()
					if len(owed) == 0 {
						return "no takeover record write owed", true
					}
				}
				if err := owed.overdue(time.Now()); err != nil {
					t.Fatalf("%s: %s's listener: %v", label, s.Role, err)
				}
				return fmt.Sprintf("%d takeover record write(s) owed", len(owed)), false
			})
		}
	}
	if ticks.known() {
		tick, due := identifierTickWrites(ticks, read(), registration, time.Now(), readyLead)
		if len(due) > 0 {
			held += len(due)
			waits = append(waits, "tick "+tick.Format(time.RFC3339))
			for subject, each := range due {
				kinds[subject] = each.kind
			}
			testwait.Until(t, label+": the writes due at "+s.Role+"'s listener's kept-role sweep tick at "+tick.Format(time.RFC3339), func() (string, bool) {
				landed, err := identifierTickLanded(ticks, tick, due, read(), time.Now())
				if err != nil {
					t.Fatalf("%s: %s's listener: %v", label, s.Role, err)
				}
				return fmt.Sprintf("%d write(s) due by the tick", len(due)), landed
			})
		}
	}
	if held == 0 {
		return 0
	}
	byKind := map[string]int{}
	for _, kind := range kinds {
		byKind[kind]++
	}
	waited := time.Since(began)
	total, _ := identifierTakeoverWaited.LoadOrStore(s, new(atomic.Int64))
	sum := time.Duration(total.(*atomic.Int64).Add(int64(waited)))
	t.Logf("takeover-settle: role=%s case=%s label=%q held=%d kinds=%v waits=%q t0=%s waited=%s stack_waited=%s", s.Role, t.Name(), label, held, byKind, waits, ticks.t0.Format(time.RFC3339Nano), waited.Round(time.Millisecond), sum.Round(time.Millisecond))
	return held
}

// identifierLapse is what a lapse of a session took (lapseListenerSession): the wait for its
// consumer to stand after its registration, the reap's wait from the rewrite, and the deletes of its
// consumer its relay made before the reap's own.
type identifierLapse struct {
	consumerWait, reapWait time.Duration
	restarts               int
}

// identifierConsumerRestartBound bounds the wait for a registered session's consumer to stand
// (identifierAwaitConsumer). The registration creates the consumer before it answers
// (registerPass, cmd/listener/api.go:3828 at W 6cece6d2, :2781 at B d00d0711) and then
// hands the session to its relay (:4228 at W, :2867 at B), whose restart deletes a consumer holding
// unacknowledged frames and creates it again (RestartAtFloor, internal/bus/session_consumers.go:683
// then :702 at W, :739 then :755 at B) within one call budget of 5 s (relayRestartCallBudget,
// cmd/listener/session_relay.go:1339 at W, :1242 at B; sessionConsumerCallTimeout,
// session_delivery.go:88 at W, :47 at B). The fixture's sessions answer no frame, so their consumers
// hold such frames. A read can fall just after the delete, so the bound is twice that budget.
const identifierConsumerRestartBound = 10 * time.Second

// identifierAwaitConsumer waits until read finds a registered session's consumer standing, reading
// again at each create advisory of that consumer on created, for at most bound, and answers how
// long it waited. A session whose record read finds none is no registration to wait on, and fails at
// once.
func identifierAwaitConsumer(read func() identifierSessionReapReading, created <-chan *natsgo.Msg, bound time.Duration) (time.Duration, error) {
	began := time.Now()
	timer := time.NewTimer(bound)
	defer timer.Stop()
	for {
		reading := read()
		switch {
		case !reading.record:
			return time.Since(began), errors.New("the session to lapse holds no record")
		case reading.consumer:
			return time.Since(began), nil
		}
		select {
		case <-created:
		case <-timer.C:
			return time.Since(began), fmt.Errorf("the session to lapse held no consumer within %s of its registration", bound)
		}
	}
}

// identifierReapEvent is one event a wait for a session's reap reads (identifierReapWatch).
type identifierReapEvent int

const (
	identifierReapRecordDeleted identifierReapEvent = iota
	identifierReapFloor
	identifierReapConsumerDeleted
)

// identifierReapWatch is what a wait for a lapsed session's reap has observed. The reaper deletes
// the record (internal/session/reaper.go:239 at W 6cece6d2, :194 at B d00d0711) and then, in the
// same pass and under the session's lock (cmd/listener/session_consumer_delete.go:168 at W, :213 at
// B), records the consumer's resume floor before it deletes the consumer
// (internal/bus/session_consumers.go:849 then :854 at W, :925 then :930 at B). The session's relay
// deletes that consumer and creates it again under the same lock each time it restarts one holding
// unacknowledged frames (RestartAtFloor, :683 then :702 at W, :739 then :755 at B): at a registration
// that wakes it, and after each pause, 2 s doubling to 30 s, that follows a frame unanswered for 3 s
// (cmd/listener/session_relay.go:78,96-97 at W, :124-126 at B). So a delete advisory before the
// floor is a restart's, and the consumer counts as deleted only where a read made at the floor or at
// a delete advisory after it finds none: the reaper's delete drops the start a restart would create
// the consumer at (session_consumers.go:853 at W, :929 at B), so no restart brings it back after the floor.
type identifierReapWatch struct {
	deleted, floored, removed bool
	restarts                  int
}

// observe takes in event, reading whether the consumer stands (stands) where event can settle it.
func (w *identifierReapWatch) observe(event identifierReapEvent, stands func() bool) {
	switch event {
	case identifierReapRecordDeleted:
		w.deleted = true
		return
	case identifierReapFloor:
		w.floored = true
	case identifierReapConsumerDeleted:
		if !w.floored {
			w.restarts++
			return
		}
	}
	if !w.removed {
		w.removed = !stands()
	}
}

// done reports whether the reap's record delete, floor and consumer delete have all been observed.
func (w identifierReapWatch) done() bool { return w.deleted && w.floored && w.removed }

// lapseListenerSession has the stack's listener reap sessionID as it reaps a session left
// unrenewed past its gone horizon. It waits for the session's consumer to stand
// (identifierAwaitConsumer), rewrites the session's record at its current revision with only
// updated_at changed, moved a minute past the gone horizon the listener runs with
// (listenerSessionWindows), and reads that revision back. It then waits, for at most reapBound from
// the rewrite, until the listener's own reaper has deleted the record, written the resume floor and
// deleted the consumer (identifierReapWatch), and reads each state back. It fails t, naming the
// stack, where the session holds no record, its consumer does not stand in time, its revision moved
// before the rewrite, the rewrite reads back other than written, or the reap does not end in time.
func (s *identifierRoleStack) lapseListenerSession(t *testing.T, sessionID string) identifierLapse {
	t.Helper()
	windows := s.listenerSessionWindows(t)
	kv := s.sessionBucket(t)
	consumer, named := bus.SessionConsumerName(sessionID)
	if kv == nil || !named {
		t.Fatalf("%s: the session to lapse has no session bucket or no consumer name", s.Role)
	}
	nc := s.Probes.NATSConn
	advisory := func(kind string) string {
		return "$JS.EVENT.ADVISORY.CONSUMER." + kind + "." + bus.Stream + "." + consumer
	}
	created := make(chan *natsgo.Msg, 8)
	createSub, err := nc.ChanSubscribe(advisory("CREATED"), created)
	if err != nil {
		t.Fatalf("%s: subscribe to the session consumer's create advisory: %v", s.Role, err)
	}
	defer func() { _ = createSub.Unsubscribe() }()
	// One channel takes the floor and the delete advisories, so they reach identifierReapWatch in the
	// order the server sent them on this connection.
	floorSubject := bus.SessionResumeSubject(sessionID)
	reaped := make(chan *natsgo.Msg, 16)
	floorSub, err := nc.ChanSubscribe(floorSubject, reaped)
	if err != nil {
		t.Fatalf("%s: subscribe to the session's resume floor: %v", s.Role, err)
	}
	defer func() { _ = floorSub.Unsubscribe() }()
	deleteSub, err := nc.ChanSubscribe(advisory("DELETED"), reaped)
	if err != nil {
		t.Fatalf("%s: subscribe to the session consumer's delete advisory: %v", s.Role, err)
	}
	defer func() { _ = deleteSub.Unsubscribe() }()
	if err := nc.Flush(); err != nil {
		t.Fatalf("%s: flush the reap's subscriptions: %v", s.Role, err)
	}
	read := func() identifierSessionReapReading { return s.readSessionReap(t, kv, sessionID) }
	var lapse identifierLapse
	if lapse.consumerWait, err = identifierAwaitConsumer(read, created, identifierConsumerRestartBound); err != nil {
		t.Fatalf("%s: %v", s.Role, err)
	}
	// The relay's later creates would fill a channel nobody reads any more.
	_ = createSub.Unsubscribe()
	watcher, err := kv.Watch(sessionID, natsgo.UpdatesOnly())
	if err != nil {
		t.Fatalf("%s: watch the session record: %v", s.Role, err)
	}
	defer func() { _ = watcher.Stop() }()
	info, err := s.Probes.NATSJetStream.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("%s: read the notification stream: %v", s.Role, err)
	}
	current, err := kv.Get(sessionID)
	if err != nil {
		t.Fatalf("%s: read the session record to lapse: %v", s.Role, err)
	}
	raw := current.Value()
	start, end, err := identifierUpdatedAtSpan(raw)
	if err != nil {
		t.Fatalf("%s: %v", s.Role, err)
	}
	lapsed := strconv.FormatInt(time.Now().Add(-windows.horizon-time.Minute).UnixMilli(), 10)
	value := slices.Concat(raw[:start], []byte(lapsed), raw[end:])
	revision, err := kv.Update(sessionID, value, current.Revision())
	if err != nil {
		t.Fatalf("%s: rewrite the session record at its revision %d: %v", s.Role, current.Revision(), err)
	}
	began := time.Now()
	written, err := kv.GetRevision(sessionID, revision)
	if err != nil {
		t.Fatalf("%s: read the rewritten session record back: %v", s.Role, err)
	}
	if got := written.Value(); !bytes.Equal(got, value) || !bytes.Equal(got[:start], raw[:start]) || !bytes.Equal(got[len(got)-(len(raw)-end):], raw[end:]) {
		t.Fatalf("%s: the rewritten session record reads back other than its record with updated_at alone moved", s.Role)
	}
	timer := time.NewTimer(windows.reapBound())
	defer timer.Stop()
	stands := func() bool { return read().consumer }
	var watch identifierReapWatch
	for !watch.done() {
		select {
		case entry := <-watcher.Updates():
			if entry == nil || entry.Revision() <= revision {
				continue
			}
			if entry.Operation() == natsgo.KeyValuePut {
				t.Fatalf("%s: the lapsed session's record was written again before its reap", s.Role)
			}
			watch.observe(identifierReapRecordDeleted, stands)
		case msg := <-reaped:
			event := identifierReapConsumerDeleted
			if msg.Subject == floorSubject {
				event = identifierReapFloor
			}
			watch.observe(event, stands)
		case <-timer.C:
			t.Fatalf("%s's listener did not reap the lapsed session within %s (record deleted %t, resume floor written %t, consumer deleted after it %t, relay restarts before it %d)",
				s.Role, windows.reapBound(), watch.deleted, watch.floored, watch.removed, watch.restarts)
		}
	}
	lapse.reapWait, lapse.restarts = time.Since(began), watch.restarts
	if reading := read(); reading.record || reading.consumer {
		t.Fatalf("%s: the reaped session still holds record=%t consumer=%t", s.Role, reading.record, reading.consumer)
	}
	floor, err := s.Probes.NATSJetStream.GetLastMsg(bus.Stream, floorSubject)
	if err != nil || floor.Sequence <= info.State.LastSeq {
		t.Fatalf("%s: the stream holds no resume floor of the reaped session written after its rewrite (%v)", s.Role, err)
	}
	return lapse
}

// identifierUpdatedAtSpan is where the digits of a session record's one updated_at member stand in
// its bytes, as the listener writes it: `"updated_at":` and a non-negative integer.
func identifierUpdatedAtSpan(raw []byte) (start, end int, err error) {
	key := []byte(`"updated_at":`)
	if n := bytes.Count(raw, key); n != 1 {
		return 0, 0, fmt.Errorf("the session record holds %d updated_at members, want one", n)
	}
	start = bytes.Index(raw, key) + len(key)
	end = start
	for end < len(raw) && raw[end] >= '0' && raw[end] <= '9' {
		end++
	}
	if end == start {
		return 0, 0, errors.New("the session record's updated_at is no integer")
	}
	return start, end, nil
}

// identifierSessionConsumerPrefix is what bus.SessionConsumerName puts before a session id.
var identifierSessionConsumerPrefix = func() string {
	name, _ := bus.SessionConsumerName("x")
	return strings.TrimSuffix(name, "x")
}()

// identifierSessionOfConsumer is the session whose consumer the stream names name, and whether name
// is one: the harness's listeners name each session consumer as bus.SessionConsumerName does
// (ENVOY_CONSUMER_NAMES=fixed).
func identifierSessionOfConsumer(name string) (string, bool) {
	id, ok := strings.CutPrefix(name, identifierSessionConsumerPrefix)
	if !ok {
		return "", false
	}
	if fixed, valid := bus.SessionConsumerName(id); !valid || fixed != name {
		return "", false
	}
	return id, true
}

// TestIdentifierSessionReapOwedDecision holds the reap settle's decision to each step of the
// reaper's order: record delete, floor recorded, consumer delete.
func TestIdentifierSessionReapOwedDecision(t *testing.T) {
	const horizon, lead = time.Hour, 2 * time.Minute
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name    string
		reading identifierSessionReapReading
		owed    bool
	}{
		{"record written now", identifierSessionReapReading{record: true, updatedAt: now, consumer: true}, false},
		{"record a second short of the lead", identifierSessionReapReading{record: true, updatedAt: now.Add(-horizon + lead + time.Second), consumer: true}, false},
		{"record at the lead", identifierSessionReapReading{record: true, updatedAt: now.Add(-horizon + lead), consumer: true}, true},
		{"record past the horizon", identifierSessionReapReading{record: true, updatedAt: now.Add(-horizon - time.Minute), consumer: true}, true},
		{"record past the horizon with no consumer", identifierSessionReapReading{record: true, updatedAt: now.Add(-horizon - time.Minute)}, true},
		{"record that holds no time", identifierSessionReapReading{record: true, consumer: true}, true},
		{"record gone, consumer standing", identifierSessionReapReading{consumer: true}, true},
		{"record and consumer gone", identifierSessionReapReading{}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := identifierSessionReapOwed(c.reading, now, horizon, lead); got != c.owed {
				t.Errorf("owed=%v, want %v", got, c.owed)
			}
		})
	}
}

// TestIdentifierReapWatchEndsOnTheReapersOwnConsumerDelete replays the events a lapse's wait reads
// (identifierReapWatch) where the session's relay restarted its consumer before the reap: the
// restart's delete advisory, the record's delete, and the floor, read while the reaper's consumer
// delete is still to come. None of them ends the wait; the delete advisory after the floor whose
// read finds the consumer gone does. A delete before the floor reads nothing and counts as a
// restart, a floor whose read finds the consumer gone already ends the wait, and no consumer delete
// ends it without the record's.
func TestIdentifierReapWatchEndsOnTheReapersOwnConsumerDelete(t *testing.T) {
	t.Parallel()
	stands, reads := true, 0
	read := func() bool { reads++; return stands }
	var live identifierReapWatch
	live.observe(identifierReapConsumerDeleted, read)
	live.observe(identifierReapRecordDeleted, read)
	live.observe(identifierReapFloor, read)
	if live.done() || live.restarts != 1 || reads != 1 {
		t.Fatalf("a restart's delete, the record's delete and a floor whose read finds the consumer standing: %+v after %d reads, want the wait going on after the floor's one read", live, reads)
	}
	stands = false
	live.observe(identifierReapConsumerDeleted, read)
	if !live.done() || live.restarts != 1 {
		t.Fatalf("the delete after the floor whose read finds the consumer gone: %+v, want the wait ended", live)
	}

	unread := func() bool { t.Fatal("a delete before the floor read the consumer"); return false }
	var restarted identifierReapWatch
	restarted.observe(identifierReapRecordDeleted, unread)
	restarted.observe(identifierReapConsumerDeleted, unread)
	if restarted.done() || restarted.restarts != 1 {
		t.Fatalf("a restart's delete after the record's: %+v, want one restart and the wait going on", restarted)
	}

	gone := func() bool { return false }
	var dropped identifierReapWatch
	dropped.observe(identifierReapRecordDeleted, gone)
	dropped.observe(identifierReapFloor, gone)
	if !dropped.done() {
		t.Fatalf("a floor whose read finds the consumer gone already: %+v, want the wait ended", dropped)
	}

	var kept identifierReapWatch
	kept.observe(identifierReapFloor, gone)
	kept.observe(identifierReapConsumerDeleted, gone)
	if kept.done() {
		t.Fatalf("a floor and a consumer delete with the record never deleted: %+v, want the wait going on", kept)
	}
}

// TestIdentifierAwaitConsumerWaitsOutARelayRestart holds the wait for a registered session's
// consumer (identifierAwaitConsumer) to a read at each create advisory: a read that falls between a
// relay restart's delete and its create waits for the create rather than failing, a session with no
// record fails at once, and a consumer no create brings back fails once the bound passes.
func TestIdentifierAwaitConsumerWaitsOutARelayRestart(t *testing.T) {
	t.Parallel()
	readings := []identifierSessionReapReading{{record: true}, {record: true, consumer: true}}
	read := func() identifierSessionReapReading {
		reading := readings[0]
		readings = readings[1:]
		return reading
	}
	created := make(chan *natsgo.Msg, 1)
	created <- &natsgo.Msg{}
	if _, err := identifierAwaitConsumer(read, created, time.Minute); err != nil || len(readings) != 0 {
		t.Fatalf("a read in a restart's gap, then a create: err=%v with %d readings left, want the second read's consumer", err, len(readings))
	}
	if _, err := identifierAwaitConsumer(func() identifierSessionReapReading { return identifierSessionReapReading{consumer: true} }, nil, time.Minute); err == nil || !strings.Contains(err.Error(), "holds no record") {
		t.Fatalf("a session with no record: err=%v, want it failing at once", err)
	}
	missing := func() identifierSessionReapReading { return identifierSessionReapReading{record: true} }
	if _, err := identifierAwaitConsumer(missing, make(chan *natsgo.Msg), 10*time.Millisecond); err == nil || !strings.Contains(err.Error(), "held no consumer within 10ms") {
		t.Fatalf("a consumer no create brings back: err=%v, want it failing at the bound", err)
	}
}

// TestIdentifierOwedReapsBoundsEachSessionFromItsOwnRead replays a wait over sessions registered
// minutes apart, as a stack's start and the cases after it register them. The wait finds the
// stack's sessions owed; once the reaper has taken them, a pass past their horizon, it finds owed a
// case's session that was not owed when the wait began. Each is held from the read that found it
// owed, so one bound past the wait's start the case's session is still within its bound, and a
// session the reaper never takes is past it once its own bound has run.
func TestIdentifierOwedReapsBoundsEachSessionFromItsOwnRead(t *testing.T) {
	windows := identifierSessionWindows{horizon: time.Hour, reapInterval: time.Minute}
	began := time.Date(2026, 12, 14, 19, 49, 1, 0, time.UTC)
	reaped := began.Add(2*time.Minute + 41*time.Second)
	caseSession := identifierSessionReapReading{record: true, updatedAt: began.Add(-56*time.Minute - 5*time.Second), consumer: true}
	if identifierSessionReapOwed(caseSession, began, windows.horizon, identifierSessionReapLead) ||
		!identifierSessionReapOwed(caseSession, reaped, windows.horizon, identifierSessionReapLead) {
		t.Fatal("the case's session must come within the lead after the wait began and before the stack's sessions are reaped")
	}

	owed := identifierOwedReaps{}
	owed.hold(map[string]bool{"stack-shared": true, "stack-broker": true}, began)
	delete(owed, "stack-shared")
	delete(owed, "stack-broker")
	owed.hold(map[string]bool{"case": true}, reaped)
	owed.hold(map[string]bool{"case": true}, reaped.Add(time.Minute))

	if id, held := owed.longest(began.Add(windows.reapBound() + time.Second)); id != "case" || held > windows.reapBound() {
		t.Errorf("one bound past the wait's start: %q held %s, want the case's session within the %s bound", id, held, windows.reapBound())
	}
	if id, held := owed.longest(reaped.Add(windows.reapBound() + time.Second)); id != "case" || held <= windows.reapBound() {
		t.Errorf("one bound past the case's first read: %q held %s, want the case's session past the %s bound", id, held, windows.reapBound())
	}
}

// TestIdentifierTakeoverWriteWaitKeepsSweepWritesOutOfTheWindow holds the settle's wait for the
// writes a listener's kept-role sweep makes to takeover and handover records (awaitTakeoverWrites)
// to a stream of its own, written as reply-controls' successor and role branches and a listener's
// passes write it: a direct message to a replaced session, the claim's handover record, and a
// takeover record of a role taken from its holder. A handover record owes its copy once the replaced
// session stops reading live, every record owes a refresh once its last write is fifteen minutes old,
// and a takeover record owes its finish an hour after its claim; each is held only once its write
// comes due within the ready lead of a 20 s window, and a record whose due write does not come is
// named at the bound. A window opened without the wait, in which the copy or the refresh then lands,
// fails its B-to-H comparison naming the calls the other side's window lacks; once the record is
// written it owes nothing, so a window the wait readies holds no call and compares equal.
func TestIdentifierTakeoverWriteWaitKeepsSweepWritesOutOfTheWindow(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	js, err := bustest.Connect(t, url).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	const role, previous, successor = "ar1rpsucc-1", "ar1-rp1-successor-old", "ar1-rp1-successor-new"
	const eventID = "0195d1a03242700080000000000000d1"
	lead := identifierSettleReadyLead(false, identifierWindowSpanBound)
	publish := func(subject, msgID string, body map[string]any) uint64 {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		msg := natsgo.NewMsg(subject)
		msg.Data = data
		if msgID != "" {
			msg.Header.Set(natsgo.MsgIdHdr, msgID)
		}
		ack, err := js.PublishMsg(msg)
		if err != nil {
			t.Fatalf("publish on %s: %v", subject, err)
		}
		return ack.Sequence
	}
	read := func() []identifierTakeoverReading {
		t.Helper()
		readings, err := identifierTakeoverReadings(js)
		if err != nil {
			t.Fatal(err)
		}
		return readings
	}
	find := func(readings []identifierTakeoverReading, subject string) identifierTakeoverReading {
		t.Helper()
		for _, reading := range readings {
			if reading.subject == subject {
				return reading
			}
		}
		t.Fatalf("no reading of %s in %+v", subject, readings)
		return identifierTakeoverReading{}
	}
	window := func(during func()) *identifierRequestEffectDelta {
		t.Helper()
		head := func() uint64 {
			info, err := js.StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			return info.State.LastSeq
		}
		start, before := time.Now(), head()
		during()
		after, end := head(), time.Now()
		calls := []map[string]any{}
		for seq := before + 1; seq <= after; seq++ {
			msg, err := js.GetMsg(bus.Stream, seq)
			if err != nil {
				t.Fatal(err)
			}
			calls = append(calls, map[string]any{
				"stream": bus.Stream, "sequence": json.Number(strconv.FormatUint(seq, 10)),
				"stored_at": msg.Time.UTC().Format(time.RFC3339Nano), "subject": msg.Subject,
				"headers": identifierEffectHeaders(msg.Header), "data": identifierEffectPayload(msg.Data),
			})
		}
		return wtobFxDelta(identifierTimeWindow{Start: start, End: end}, nil, map[string][]map[string]any{"nats": calls}, map[string]int64{"nats_stream_head": int64(after - before)})
	}
	compare := func(h *identifierRequestEffectDelta) identifierComparisonResult {
		return wtobFxCompare(compareBToH, wtobFxNeutral(window(func() {}), nil), wtobFxNeutral(h, nil), identifierWToBRules{}, nil)
	}
	mustName := func(what string, res identifierComparisonResult) {
		t.Helper()
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, "effect:nats-calls-right[0]") }) {
			t.Errorf("%s must fail naming the write: %v", what, res.Differences)
			return
		}
		t.Logf("must-fail control, %s: %v", what, res.Differences)
	}

	message := publish(contracts.LegacyAgentSubject(previous), "dm-"+eventID, map[string]any{"event_id": eventID, "topic": contracts.LegacyAgentSubject(previous), "payload": "Reply branch direct message."})
	handover := bus.HandoverSubject(role, previous, successor)
	claimedAt := time.Now()
	publish(handover, "", map[string]any{"role": "", "previous": "", "claimed_at": claimedAt.UnixMilli()})
	takeover := bus.TakeoverSubject("ar1rprole-2", "ar1-rp2-role-old", "eb447d510033410555dc9f4e5bef506e")
	publish(takeover, "", map[string]any{"role": "ar1rprole-2", "previous": "ar1-rp2-role-old", "claimed_at": claimedAt.UnixMilli(), "next": 1})

	claimed := read()
	if h, tk := find(claimed, handover), find(claimed, takeover); len(claimed) != 2 || h.previous != previous || h.successor != successor || h.last != message || h.passed() || h.sequence == 0 ||
		tk.previous != "ar1-rp2-role-old" || tk.successor != "" || tk.next != 1 || !tk.claimedAt.Equal(time.UnixMilli(claimedAt.UnixMilli())) {
		t.Fatalf("the two records must read with their sessions, their last writes and the replaced session's last message %d: %+v", message, claimed)
	}
	now := time.Now()
	registered := func(ago time.Duration) func(string) identifierSessionReapReading {
		return func(session string) identifierSessionReapReading {
			if session != previous {
				t.Fatalf("the wait read the registration of %s, want the replaced session %s", session, previous)
			}
			return identifierSessionReapReading{record: true, updatedAt: now.Add(-ago), consumer: true}
		}
	}
	unregistered := func(string) identifierSessionReapReading { return identifierSessionReapReading{} }
	if held := (identifierOwedTakeovers{}).hold(claimed, registered(time.Second), now, lead); held != 0 {
		t.Errorf("fresh records whose replaced session reads live past the lead owe no write yet: held %d", held)
	}
	if gone := (identifierOwedTakeovers{}); gone.hold(claimed, unregistered, now, lead) != 1 || gone[handover].kind != "copy" {
		t.Errorf("a replaced session the bucket holds no record of owes its copy at once: %+v", gone)
	}

	owed := identifierOwedTakeovers{}
	if held := owed.hold(claimed, registered(contracts.SessionLiveWindow-20*time.Second), now, lead); held != 1 || owed[handover].kind != "copy" || !owed[handover].from.Equal(now.Add(20*time.Second)) {
		t.Fatalf("a replaced session that stops reading live within the lead owes its copy from that moment: held %d %+v", held, owed)
	}
	if err := owed.overdue(now.Add(20*time.Second + identifierTakeoverWriteBound)); err != nil {
		t.Errorf("a copy owed within its bound is not overdue: %v", err)
	}
	want := fmt.Sprintf("reads %s's subject from 0 (floor_missed=false) while that subject's last message is %d", previous, message)
	if err := owed.overdue(now.Add(20*time.Second + identifierTakeoverWriteBound + time.Second)); err == nil || !strings.Contains(err.Error(), "the takeover record "+handover+" still owes its copy") || !strings.Contains(err.Error(), want) {
		t.Errorf("a copy still owed past its bound must be named: %v", err)
	} else {
		t.Logf("must-fail control, a copy still owed past its bound: %v", err)
	}
	mustName("a window the copy lands in", compare(window(func() {
		handed := contracts.LegacyAgentSubject(successor)
		publish(handed, handed+":handover:"+eventID, map[string]any{"event_id": eventID, "topic": handed, "payload": "Reply branch direct message."})
		publish(handover, "", map[string]any{"role": "", "previous": "", "claimed_at": claimedAt.UnixMilli(), "next": message + 1})
	})))
	copied := read()
	owed.release(copied)
	if h := find(copied, handover); len(owed) != 0 || !h.passed() || h.next != message+1 {
		t.Fatalf("a record written since it was held, past its replaced session's last message, owes nothing: %+v, held %+v", copied, owed)
	}
	if held := owed.hold(copied, registered(contracts.SessionLiveWindow+time.Minute), time.Now(), lead); held != 0 {
		t.Errorf("records written moments ago owe no write within the lead: held %d %+v", held, owed)
	}
	if res := compare(window(func() {})); !res.Equal {
		t.Errorf("a window the wait readies once the copy is written must compare equal: %v", res.Differences)
	}

	written := find(copied, handover).written
	refresh := identifierOwedTakeovers{}
	if held := refresh.hold(copied, registered(contracts.SessionLiveWindow+time.Hour), written.Add(identifierTakeoverRecordRefresh-20*time.Second), lead); held != 2 ||
		refresh[handover].kind != "refresh" || !refresh[handover].from.Equal(written.Add(identifierTakeoverRecordRefresh)) || refresh[takeover].kind != "refresh" {
		t.Fatalf("records whose last writes come fifteen minutes old within the lead owe their refresh: held %d %+v", held, refresh)
	}
	if err := refresh.overdue(written.Add(identifierTakeoverRecordRefresh + identifierTakeoverWriteBound + time.Second)); err == nil || !strings.Contains(err.Error(), "still owes its refresh") {
		t.Errorf("a refresh still owed past its bound must be named: %v", err)
	} else {
		t.Logf("must-fail control, a refresh still owed past its bound: %v", err)
	}
	mustName("a window the refresh lands in", compare(window(func() {
		publish(handover, "", map[string]any{"role": "", "previous": "", "claimed_at": claimedAt.UnixMilli(), "next": message + 1})
	})))
	refresh.release(read())
	if _, still := refresh[takeover]; len(refresh) != 1 || !still {
		t.Errorf("only the record written since it was held is released: %+v", refresh)
	}

	recent := find(copied, takeover)
	recent.written = recent.claimedAt.Add(50 * time.Minute)
	finish := identifierOwedTakeovers{}
	if held := finish.hold([]identifierTakeoverReading{recent}, unregistered, recent.claimedAt.Add(identifierTakeoverRecordLife-20*time.Second), lead); held != 1 ||
		finish[takeover].kind != "finish" || !finish[takeover].from.Equal(recent.claimedAt.Add(identifierTakeoverRecordLife)) {
		t.Errorf("a takeover record whose hour since its claim ends within the lead owes its finish: %+v", finish)
	}
	recent.finished = true
	if held := (identifierOwedTakeovers{}).hold([]identifierTakeoverReading{recent}, unregistered, recent.claimedAt.Add(2*identifierTakeoverRecordLife), lead); held != 0 {
		t.Errorf("a finished record owes no write: held %d", held)
	}

	later := publish(contracts.LegacyAgentSubject(previous), "dm-later", map[string]any{"event_id": "0195d1a03242700080000000000000d2", "payload": "A later message."})
	again := find(read(), handover)
	if kind, at, owes := again.nextWrite(registered(contracts.SessionLiveWindow + time.Minute)); again.passed() || again.last != later || !owes || kind != "copy" || at.After(now) {
		t.Errorf("a message sent to the replaced session after its copy owes a copy again at once: %+v %s %s %t", again, kind, at, owes)
	}
	if !(identifierTakeoverReading{floorMissed: true}).passed() || (identifierTakeoverReading{floorMissed: true, last: message}).passed() {
		t.Error("a pass that found no floor owes no copy only where the subject holds no message")
	}
}

// TestIdentifierSweepTickHoldsOnlyATickWithAWriteDue holds the settle's tick rule
// (identifierSweepTicks, identifierTickWrites, identifierTickLanded, identifierWindowMetTick) to
// records whose writes come due before, inside and after a tick's span, under the ready lead of a
// 20 s window. The first write a held record gets teaches the tick. A tick whose span opens within
// the lead holds the writes due by it, and its sure writes landing in its span pass; a tick with no
// write due, and one beyond the lead, hold nothing. A write off the tick, a sure write missing once
// the span has ended, and a window that outlasted its bound and met a tick are named. A restarted
// listener is another process, which has no tick until it is learned again. The window that a
// tick's write lands in when no settle waited fails by name
// (TestIdentifierTakeoverWriteWaitKeepsSweepWritesOutOfTheWindow).
func TestIdentifierSweepTickHoldsOnlyATickWithAWriteDue(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 21, 22, 1, 9, 0, time.UTC)
	lead := identifierSettleReadyLead(false, identifierWindowSpanBound)
	unregistered := func(string) identifierSessionReapReading { return identifierSessionReapReading{} }
	record := func(name string, sequence uint64, written time.Time) identifierTakeoverReading {
		return identifierTakeoverReading{subject: bus.TakeoverSubject("ar1rprole-2", "ar1-rp2-role-old", name), previous: "ar1-rp2-role-old",
			sequence: sequence, written: written, claimedAt: t0.Add(-30 * time.Minute)}
	}
	sure := record("a", 10, t0.Add(-12*time.Minute))
	inSpan := record("b", 20, t0.Add(-10*time.Minute-5*time.Second))
	later := record("c", 30, t0.Add(-9*time.Minute))
	written := func(r identifierTakeoverReading, at time.Time) identifierTakeoverReading {
		r.sequence++
		r.written = at
		return r
	}

	taught := record("t", 5, t0.Add(-16*time.Minute))
	owed := identifierOwedTakeovers{}
	if held := owed.hold([]identifierTakeoverReading{taught}, unregistered, t0.Add(-75*time.Second), lead); held != 1 {
		t.Fatalf("a refresh due within the lead must be held: held %d", held)
	}
	if _, ok := owed.moved([]identifierTakeoverReading{taught}); ok {
		t.Error("a held record not written since must not teach the tick")
	}
	first, ok := owed.moved([]identifierTakeoverReading{written(taught, t0)})
	ticks := identifierSweepTicks{t0: first.written, learned: first.subject}
	if !ok || !ticks.t0.Equal(t0) || ticks.learned != taught.subject {
		t.Fatalf("the first write of a held record must teach the tick: %+v", ticks)
	}

	now := t0.Add(4*time.Minute + 30*time.Second)
	tick, due := identifierTickWrites(ticks, []identifierTakeoverReading{sure, inSpan, later}, unregistered, now, lead)
	if want := t0.Add(identifierKeptRoleSweepInterval); !tick.Equal(want) || len(due) != 2 || !due[sure.subject].sure || due[inSpan.subject].sure {
		t.Fatalf("the next tick %s must hold the refresh due before its span as sure and the one due inside it as not: tick %s due %+v", want, tick, due)
	}
	if _, idle := identifierTickWrites(ticks, []identifierTakeoverReading{later}, unregistered, now, lead); len(idle) != 0 {
		t.Errorf("a tick within the lead with no write due must hold nothing: %+v", idle)
	}
	if _, far := identifierTickWrites(ticks, []identifierTakeoverReading{sure, inSpan}, unregistered, t0.Add(4*time.Minute), lead); len(far) != 0 {
		t.Errorf("a tick whose span opens beyond the lead must hold nothing: %+v", far)
	}

	landing := tick.Add(3 * time.Second)
	if landed, err := identifierTickLanded(ticks, tick, due, []identifierTakeoverReading{written(sure, landing), inSpan, later}, landing.Add(time.Second)); landed || err != nil {
		t.Errorf("a tick whose span is open with a due write not yet landed must go on waiting: landed=%t err=%v", landed, err)
	}
	if landed, err := identifierTickLanded(ticks, tick, due, []identifierTakeoverReading{written(sure, landing), inSpan, later}, tick.Add(identifierSweepWriteSlack+time.Second)); !landed || err != nil {
		t.Errorf("a tick whose sure write landed in its span must pass once the span ends, the write due inside it left to the next tick: landed=%t err=%v", landed, err)
	}
	if landed, err := identifierTickLanded(ticks, tick, due, []identifierTakeoverReading{written(sure, landing), written(inSpan, landing), later}, landing.Add(time.Second)); !landed || err != nil {
		t.Errorf("a tick whose due writes have all landed must pass at once: landed=%t err=%v", landed, err)
	}
	if _, err := identifierTickLanded(ticks, tick, due, []identifierTakeoverReading{written(sure, tick.Add(2*identifierSweepWriteSlack)), inSpan, later}, tick.Add(3*identifierSweepWriteSlack)); err == nil || !strings.Contains(err.Error(), "the takeover record "+sure.subject+" was written at") || !strings.Contains(err.Error(), "off the kept-role sweep's tick") {
		t.Errorf("a write off the tick must be named: %v", err)
	} else {
		t.Logf("must-fail control, a write off the tick: %v", err)
	}
	if _, err := identifierTickLanded(ticks, tick, due, []identifierTakeoverReading{sure, inSpan, later}, tick.Add(identifierSweepWriteSlack+time.Second)); err == nil || !strings.Contains(err.Error(), "the takeover record "+sure.subject+" owed its refresh by the kept-role sweep's tick") {
		t.Errorf("a sure write missing once the tick's span ended must be named: %v", err)
	} else {
		t.Logf("must-fail control, a late tick or a write that did not come at it: %v", err)
	}

	const label = "H-reply before reply-comment-v2/role/leading"
	bound := identifierWindowSpanBound
	if err := identifierWindowMetTick(ticks, label, tick.Add(-10*time.Second), bound, tick.Add(25*time.Second)); err == nil ||
		!strings.Contains(err.Error(), fmt.Sprintf("the window %q outlasted its bound %s (span 35s", label, bound)) || !strings.Contains(err.Error(), "met the kept-role sweep's tick at "+tick.Format(time.RFC3339Nano)) {
		t.Errorf("a window that outlasted its bound and met a tick must be named with its bound, span and tick: %v", err)
	} else {
		t.Logf("must-fail control, a window that outlasted its bound and met a tick: %v", err)
	}
	if err := identifierWindowMetTick(ticks, label, tick.Add(-10*time.Second), bound, tick.Add(5*time.Second)); err != nil {
		t.Errorf("a window within its bound must pass, though it met a tick: %v", err)
	}
	if err := identifierWindowMetTick(ticks, label, tick.Add(20*time.Second), bound, tick.Add(time.Minute)); err != nil {
		t.Errorf("a window past its bound that met no tick must pass: %v", err)
	}
	if err := identifierWindowMetTick(identifierSweepTicks{}, label, tick.Add(-10*time.Second), bound, tick.Add(25*time.Second)); err != nil {
		t.Errorf("a window on a listener whose tick is not known yet must pass: %v", err)
	}

	original := &nativeListenerProcess{Process: &cmdtest.Process{Cmd: &exec.Cmd{Process: &os.Process{Pid: 4101}}}}
	restarted := &nativeListenerProcess{Process: &cmdtest.Process{Cmd: &exec.Cmd{Process: &os.Process{Pid: 4102}}}}
	var tickOf sync.Map
	tickOf.Store(identifierListenerProcessOf(original), ticks)
	if known, ok := tickOf.Load(identifierListenerProcessOf(original)); !ok || !known.(identifierSweepTicks).t0.Equal(t0) {
		t.Errorf("the listener process that taught the tick must keep it: %v %t", known, ok)
	}
	if known, ok := tickOf.Load(identifierListenerProcessOf(restarted)); ok {
		t.Errorf("a restarted listener must not use the old process's tick: %v", known)
	}
}

// TestIdentifierSettleReadsTheReaperAgainAfterASweepWait replays a settle whose takeover wait lasts
// past the reaper's lead: the reaper owes nothing at first, the sweep's wait holds records, and by
// its end a session's reap has come within the lead. The settle must read the reaper again and wait
// for that reap before the window opens, and stop once a sweep read holds nothing; a settle that
// read the reaper only once would open the window with the reap still owed, which the closing
// settle then waited for inside the window.
func TestIdentifierSettleReadsTheReaperAgainAfterASweepWait(t *testing.T) {
	t.Parallel()
	reapsOwed, sweepsOwed := []int{0, 3}, []int{11, 0}
	var order []string
	reaps := func() int {
		order = append(order, "reaps")
		owed := reapsOwed[0]
		reapsOwed = reapsOwed[1:]
		return owed
	}
	sweeps := func() int {
		order = append(order, "sweeps")
		owed := sweepsOwed[0]
		sweepsOwed = sweepsOwed[1:]
		return owed
	}
	reaped, swept := identifierAwaitReapsAndSweeps(reaps, sweeps)
	if want := []string{"reaps", "sweeps", "reaps", "sweeps"}; !slices.Equal(order, want) || reaped != 3 || swept != 11 {
		t.Errorf("a sweep wait must be followed by another read of the reaper, until a sweep read holds nothing: order %v reaped %d swept %d, want %v 3 11", order, reaped, swept, want)
	}
	once := []string{}
	identifierAwaitReapsAndSweeps(func() int { once = append(once, "reaps"); return 0 }, func() int { once = append(once, "sweeps"); return 0 })
	if !slices.Equal(once, []string{"reaps", "sweeps"}) {
		t.Errorf("a settle whose sweep read holds nothing must read each once: %v", once)
	}
}

// TestIdentifierQuiesceWaitsForEarlierRefreshesBeforeItsLeads holds quiesceFor's steps to their
// order (identifierQuiesceSteps): a settle that readies a window waits for the refreshes earlier
// related checks may have started before it settles and before the reaper and sweep waits, so a
// long wait leaves no lead those steps read behind; one with no lead, inside another window, makes
// no such wait; and a sweep wait that held settles again, with no second wait for earlier checks.
func TestIdentifierQuiesceWaitsForEarlierRefreshesBeforeItsLeads(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		readyLead time.Duration
		sweeps    []int
		want      []string
	}{
		{"a settle that readies a window", identifierWindowSpanBound, []int{0}, []string{"earlier", "settle", "reaps", "sweeps"}},
		{"a settle inside another window", 0, []int{0}, []string{"settle", "reaps", "sweeps"}},
		{"a settle whose sweep wait held", identifierWindowSpanBound, []int{2, 0}, []string{"earlier", "settle", "reaps", "sweeps", "reaps", "sweeps", "resettle"}},
	} {
		var order []string
		step := func(name string) func() { return func() { order = append(order, name) } }
		sweeps := c.sweeps
		identifierQuiesceSteps{
			earlier:  step("earlier"),
			settle:   step("settle"),
			resettle: step("resettle"),
			reaps:    func() int { order = append(order, "reaps"); return 0 },
			sweeps: func() int {
				order = append(order, "sweeps")
				held := sweeps[0]
				sweeps = sweeps[1:]
				return held
			},
		}.run(c.readyLead)
		if !slices.Equal(order, c.want) {
			t.Errorf("%s: steps ran %v, want %v", c.name, order, c.want)
		}
	}
}

// TestIdentifierFixtureSessionsRefreshEachCase replays a stack's case settles at three of its
// ages, the last past the listener's gone horizon. Each settle registers every fixture session
// again (renewal), so at each request, however late within the lead it comes, every fixture session
// was registered less than the lead before and owes no reap, on whichever build. A session a case
// registered itself is not the stack's to renew: it ages, and its reap is still awaited.
func TestIdentifierFixtureSessionsRefreshEachCase(t *testing.T) {
	const horizon = time.Hour
	started := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	regs := identifierListenerRegistrations{idRefSharedAgentSess: started, idRefBrokerSession: started}
	const caseSession = "0195d1a0-3242-7000-8000-00000000ca5e"
	caseRegistered := started.Add(5 * time.Minute)
	for _, age := range []time.Duration{10 * time.Minute, 50 * time.Minute, 76 * time.Minute} {
		settle := started.Add(age)
		renewed := regs.renewal()
		if slices.Contains(renewed, caseSession) {
			t.Fatalf("stack age %s: the settle renews a case's session", age)
		}
		for _, id := range renewed {
			regs[id] = settle
		}
		request := settle.Add(identifierSessionReapLead - time.Second)
		for _, id := range []string{idRefSharedAgentSess, idRefBrokerSession} {
			reading := identifierSessionReapReading{record: true, updatedAt: regs[id], consumer: true}
			if registered := request.Sub(regs[id]); registered >= identifierSessionReapLead || identifierSessionReapOwed(reading, request, horizon, identifierSessionReapLead) {
				t.Errorf("stack age %s: fixture session %s registered %s before the request, want under %s and no reap owed", age, id, registered, identifierSessionReapLead)
			}
		}
	}
	caseReading := identifierSessionReapReading{record: true, updatedAt: caseRegistered, consumer: true}
	if !identifierSessionReapOwed(caseReading, started.Add(76*time.Minute), horizon, identifierSessionReapLead) {
		t.Error("a session a case registered 71 minutes before must still be awaited")
	}
}

// identifierSettleWaits is how long one settle (quiesceResult) held for each kind of work it found
// busy: the time up to each read that found work busy counts to every kind that read found.
type identifierSettleWaits map[string]time.Duration

// String is each kind as kind=time, longest first, joined by commas, "" where nothing was busy.
func (w identifierSettleWaits) String() string {
	kinds := slices.SortedFunc(maps.Keys(w), func(a, b string) int {
		return cmp.Or(cmp.Compare(w[b], w[a]), strings.Compare(a, b))
	})
	parts := make([]string, len(kinds))
	for i, kind := range kinds {
		parts[i] = kind + "=" + w[kind].Round(time.Millisecond).String()
	}
	return strings.Join(parts, ",")
}

// identifierWindowSpanBound is the span bound of a window whose case names none: a settle that
// readies the window waits out what comes due within the bound plus identifierReadyLeadMargin
// (identifierSettleReadyLead), and a window that lasts past it is logged (logWindowSpan). A case
// names a longer one on its window's opener (openWindowWithin, beginR4WindowWithin,
// identifierBuiltRequest.WindowBound).
const identifierWindowSpanBound = 20 * time.Second

// identifierSuggestionOwedRead reads whether the suggestion outcome cursor is set, and how many
// events past it and suggestions not swept the sweep has yet to judge.
const identifierSuggestionOwedRead = `
SELECT (SELECT event_id FROM suggestion_outcome_cursor) IS NOT NULL,
       (SELECT count(*) FROM events WHERE id > (SELECT event_id FROM suggestion_outcome_cursor)),
       (SELECT count(*) FROM write_suggestions WHERE NOT swept)`

// identifierSuggestionOwed is what the suggestion outcome sweep has yet to do on a database, from a
// read of whether its cursor is set and of the events past it and suggestions not swept. A cursor
// still unset owes the first pass on the database, which judges every suggestion and sets the
// cursor whatever their ages (api/suggestion_outcomes.go judgeSuggestionPage, :348-360 at W
// 6cece6d2, :218-230 at B d00d0711 and H).
func identifierSuggestionOwed(cursorSet bool, events, suggestions int64) identifierOwed {
	var unset int64
	if !cursorSet {
		unset = 1
	}
	return identifierOwed{
		"suggestion outcome cursor unset":           unset,
		"events past the suggestion outcome cursor": events,
		"write_suggestions not swept":               suggestions,
	}
}

// identifierOwed is, by the work that owes them, how many rows that work still owes.
type identifierOwed map[string]int64

// names is each work that still owes a row, with how many, in name order; none where nothing is
// owed.
func (owed identifierOwed) names() []string {
	var names []string
	for _, work := range slices.Sorted(maps.Keys(owed)) {
		if count := owed[work]; count > 0 {
			names = append(names, fmt.Sprintf("%s: %d", work, count))
		}
	}
	return names
}

// identifierReadOwed reads the counts of work in one round trip.
func identifierReadOwed(ctx context.Context, pool *pgxpool.Pool, work []struct{ work, count string }) (identifierOwed, error) {
	owed := identifierOwed{}
	batch := &pgx.Batch{}
	for _, entry := range work {
		batch.Queue(entry.count).QueryRow(func(row pgx.Row) error {
			var count int64
			if err := row.Scan(&count); err != nil {
				return err
			}
			owed[entry.work] = count
			return nil
		})
	}
	if err := pool.SendBatch(ctx, batch).Close(); err != nil {
		return nil, fmt.Errorf("read the work the loops owe: %w", err)
	}
	return owed, nil
}

// identifierDrainClock is the time a drain reads and how it asks its question again: until asks
// done until it answers true.
type identifierDrainClock struct {
	now   func() time.Time
	until func(what string, done func() bool)
}

// identifierRealDrainClock reads the wall clock and asks again every 200 ms, under t's shared wait
// (testwait.UntilPolling): each question reads the database of the server the case measures.
func identifierRealDrainClock(t testing.TB) identifierDrainClock {
	return identifierDrainClock{now: time.Now, until: func(what string, done func() bool) {
		t.Helper()
		testwait.UntilPolling(t, 200*time.Millisecond, what, func() (bool, bool) {
			held := done()
			return held, held
		})
	}}
}

// identifierDrain reads what is owed until nothing is, and answers its first read and how long it
// waited. Once bound has passed it answers an error naming each work that still owes rows, and a
// read that fails it answers as it is.
func identifierDrain(bound time.Duration, clock identifierDrainClock, read func() (identifierOwed, error)) (identifierOwed, time.Duration, error) {
	began := clock.now()
	var first identifierOwed
	var waited time.Duration
	var failed error
	reads := 0
	clock.until("the timed loops to owe nothing", func() bool {
		owed, err := read()
		if err != nil {
			waited, failed = clock.now().Sub(began), err
			return true
		}
		if reads == 0 {
			first = owed
		}
		reads++
		names := owed.names()
		waited = clock.now().Sub(began)
		if len(names) == 0 {
			return true
		}
		if waited >= bound {
			failed = fmt.Errorf("waited %s for the timed loops to owe nothing; still owed: %s", bound, strings.Join(names, "; "))
			return true
		}
		return false
	})
	return first, waited, failed
}

// suggestionsOwed is what the suggestion outcome sweep has yet to do on the stack's database
// (identifierSuggestionOwed); nothing on a database without its cursor.
func (s *identifierRoleStack) suggestionsOwed(ctx context.Context) (identifierOwed, error) {
	var sweeps bool
	if err := s.Pool.QueryRow(ctx, `SELECT to_regclass('public.suggestion_outcome_cursor') IS NOT NULL`).Scan(&sweeps); err != nil {
		return nil, fmt.Errorf("find the suggestion outcome cursor: %w", err)
	}
	if !sweeps {
		return identifierOwed{}, nil
	}
	var cursorSet bool
	var events, suggestions int64
	if err := s.Pool.QueryRow(ctx, identifierSuggestionOwedRead).Scan(&cursorSet, &events, &suggestions); err != nil {
		return nil, fmt.Errorf("read what the suggestion outcome sweep owes: %w", err)
	}
	return identifierSuggestionOwed(cursorSet, events, suggestions), nil
}

// logSuggestionDrain logs, on a line prefixed "suggestion-drain:", what the suggestion outcome
// sweep had yet to do as a window took its hold, or the read that failed, so what each hold kept
// out of its window is read from the log.
func (s *identifierRoleStack) logSuggestionDrain(t testing.TB, label string, owed identifierOwed, err error) {
	found := "nothing"
	if names := owed.names(); err != nil {
		found = "unread: " + err.Error()
	} else if len(names) > 0 {
		found = strings.Join(names, "; ")
	}
	t.Logf("suggestion-drain: role=%s case=%s label=%q owed=%q", s.Role, t.Name(), label, found)
}

// identifierSweepHoldBound is how long taking a hold waits for its lock, and how long each of the
// hold's statements may run: a pass of the suggestion outcome sweep holds the cursor table for one
// page's transaction (judgeSuggestionPageInTransaction), which the lock waits to end.
const identifierSweepHoldBound = time.Minute

// identifierSweepMark is what the suggestion outcome sweep has written on a database, as a hold
// reads it: the cursor's event and, by id, what each suggestion holds of the sweep's judgment. Only
// the sweep writes the cursor, sets swept or changes an outcome, and it deletes no row
// (api/suggestion_outcomes.go :122-277 at W 6cece6d2, :61-186 at B d00d0711 and H); a request
// inserts its suggestions 'ignored' and not swept (api/suggestions.go persistSuggestions, :1298 at
// W, :895 at B and H, under the defaults of migrations 0070 and 0155), and a delete of a
// suggestion's source removes the row (0070's cascades). present is false on a database without
// the cursor table, which no sweep writes.
type identifierSweepMark struct {
	present     bool
	cursor      *int64
	suggestions map[string]identifierSuggestionJudgment
}

// identifierSuggestionJudgment is what a write_suggestions row holds of the sweep's judgment.
type identifierSuggestionJudgment struct {
	swept   bool
	outcome string
}

// writes names each table the sweep wrote between m and after: a moved cursor, or a suggestion
// whose judgment changed, or that a request inserted and the sweep then judged.
func (m identifierSweepMark) writes(after identifierSweepMark) []string {
	if !m.present || !after.present {
		return nil
	}
	var tables []string
	if (m.cursor == nil) != (after.cursor == nil) || (m.cursor != nil && *m.cursor != *after.cursor) {
		tables = append(tables, "suggestion_outcome_cursor")
	}
	for id, judged := range after.suggestions {
		before, had := m.suggestions[id]
		if !had {
			before = identifierSuggestionJudgment{outcome: "ignored"}
		}
		if judged != before {
			tables = append(tables, "write_suggestions")
			break
		}
	}
	return tables
}

// identifierSweepLock is a taken lock of the suggestion outcome sweep: mark reads what the sweep
// has written (identifierSweepMark) and release lets the sweep go.
type identifierSweepLock interface {
	mark() (identifierSweepMark, error)
	release() error
}

// identifierSweepHold is the hold one window, labelled label, took on the database the registry
// names key (identifierSweepHoldKey), with what the sweep had written as it took it, and terms, what
// it read then of the related checks deferred on the database (identifierMarkDeferredTerms), nil
// where none is.
type identifierSweepHold struct {
	key, label string
	lock       identifierSweepLock
	at         identifierSweepMark
	terms      *identifierDeferredTermsMark
}

// identifierSweepHoldKey is how the registry names the database at databaseURL: its server and its
// name, which every URL of the database shares whatever else it sets.
func identifierSweepHoldKey(databaseURL string) (string, error) {
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return "", fmt.Errorf("parse the database URL of a hold of the suggestion outcome sweep: %w", err)
	}
	return fmt.Sprintf("%s:%d/%s", config.Host, config.Port, config.Database), nil
}

// identifierSweepHoldRegistry is the holds taken, by database: at most one each, since a second
// lock of the cursor table would wait for the first.
type identifierSweepHoldRegistry struct {
	mu    sync.Mutex
	byKey map[string]*identifierSweepHold
}

var identifierSweepHolds = &identifierSweepHoldRegistry{byKey: map[string]*identifierSweepHold{}}

// take takes the hold on the database key names for the window labelled label, opening its lock
// with open, and answers it. Where a hold is taken on that database already it takes no second and
// answers nil: a window opened inside another is held by the outer window's hold.
func (r *identifierSweepHoldRegistry) take(key, label string, open func() (identifierSweepLock, error)) (*identifierSweepHold, error) {
	r.mu.Lock()
	if r.byKey[key] != nil {
		r.mu.Unlock()
		return nil, nil
	}
	hold := &identifierSweepHold{key: key, label: label}
	r.byKey[key] = hold
	r.mu.Unlock()
	lock, err := open()
	if err == nil {
		hold.lock = lock
		if hold.at, err = lock.mark(); err != nil {
			err = errors.Join(err, lock.release())
		}
	}
	if err != nil {
		r.mu.Lock()
		delete(r.byKey, key)
		r.mu.Unlock()
		return nil, fmt.Errorf("take the hold of the suggestion outcome sweep for the window %q: %w", label, err)
	}
	return hold, nil
}

// held reports whether a hold is taken on the database key names.
func (r *identifierSweepHoldRegistry) held(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byKey[key] != nil
}

// release releases hold, and answers an error naming each table the sweep wrote while it was held
// (identifierSweepMark.writes), each refresh of a deferred check's project that wrote inside the
// window (identifierDeferredTermsMark.writes), or the window where its hold was lost before it
// closed (its connection or transaction ended, as idle_in_transaction_session_timeout would end it)
// or did not release. Every request's, R4 and probe window that opens outside another closes through
// its hold; one inside another holds none, and the outer window's release reads it, and a mixed-build
// writer window reads its own mark (famMiscDeferredWindow). A nil hold, or one released already,
// releases nothing.
func (r *identifierSweepHoldRegistry) release(hold *identifierSweepHold) error {
	if hold == nil {
		return nil
	}
	r.mu.Lock()
	if r.byKey[hold.key] != hold {
		r.mu.Unlock()
		return nil
	}
	delete(r.byKey, hold.key)
	r.mu.Unlock()
	after, err := hold.lock.mark()
	var wrote error
	if tables := hold.at.writes(after); err == nil && len(tables) > 0 {
		wrote = fmt.Errorf("the suggestion outcome sweep wrote %s inside the window %q, which held it", strings.Join(tables, " and "), hold.label)
	}
	if err != nil {
		err = fmt.Errorf("the hold of the suggestion outcome sweep for the window %q was lost before the window closed: %w", hold.label, err)
	}
	var deferred error
	if names, termsErr := hold.terms.writes(); termsErr != nil {
		deferred = fmt.Errorf("read the deferred related checks' term statistics as the window %q closed: %w", hold.label, termsErr)
	} else if len(names) > 0 {
		deferred = errors.New(strings.Join(names, "; "))
	}
	released := hold.lock.release()
	if released != nil {
		released = fmt.Errorf("release the hold of the suggestion outcome sweep for the window %q: %w", hold.label, released)
	}
	return errors.Join(wrote, deferred, err, released)
}

// identifierSweepHeld reports whether a hold is taken on the database at databaseURL.
func identifierSweepHeld(databaseURL string) bool {
	key, err := identifierSweepHoldKey(databaseURL)
	return err == nil && identifierSweepHolds.held(key)
}

// identifierPGSweepLock holds the suggestion outcome sweep on one database: its connection's
// transaction holds suggestion_outcome_cursor in EXCLUSIVE mode, which every pass's first lock, the
// cursor's `select ... for update` (api/suggestion_outcomes.go:345 at W, :215 at B and H), waits behind,
// and which waits itself for a pass's page in progress to commit; a plain read of the table takes
// ACCESS SHARE, which EXCLUSIVE does not block. tx is nil on a database without the table.
type identifierPGSweepLock struct {
	conn *pgx.Conn
	tx   pgx.Tx
}

// identifierOpenSweepLock opens a connection of its own on databaseURL and, where the database has
// the cursor table, takes the table in EXCLUSIVE mode there, waiting at most
// identifierSweepHoldBound. A pass waiting on the lock waits under its session's lock_timeout and
// statement_timeout, and the lock lasts under the hold's idle_in_transaction_session_timeout;
// Dispatch's connections set none of them (store.go sessionSettings), so the defaults a session of
// the database starts with are the pass's, and a default that sets any refuses the hold rather
// than let a waiting pass fail inside the window or the lock end before it closes.
func identifierOpenSweepLock(databaseURL string) (identifierSweepLock, error) {
	ctx, cancel := context.WithTimeout(context.Background(), identifierSweepHoldBound)
	defer cancel()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	lock := &identifierPGSweepLock{conn: conn}
	var present bool
	timeouts := make([]string, 3)
	if err := conn.QueryRow(ctx, `SELECT to_regclass('public.suggestion_outcome_cursor') IS NOT NULL, current_setting('lock_timeout'),
		current_setting('statement_timeout'), current_setting('idle_in_transaction_session_timeout')`).Scan(&present, &timeouts[0], &timeouts[1], &timeouts[2]); err != nil {
		return nil, errors.Join(err, conn.Close(context.Background()))
	}
	for i, name := range []string{"lock_timeout", "statement_timeout", "idle_in_transaction_session_timeout"} {
		if timeouts[i] != "0" {
			return nil, errors.Join(fmt.Errorf("the database's default %s is %s, under which the hold of the suggestion outcome sweep does not hold", name, timeouts[i]), conn.Close(context.Background()))
		}
	}
	if !present {
		return lock, nil
	}
	tx, err := conn.Begin(ctx)
	if err == nil {
		_, err = tx.Exec(ctx, `LOCK TABLE suggestion_outcome_cursor IN EXCLUSIVE MODE`)
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("lock suggestion_outcome_cursor within %s: %w", identifierSweepHoldBound, err), conn.Close(context.Background()))
	}
	lock.tx = tx
	return lock, nil
}

// mark sends its reads by the simple protocol: an extended-protocol read leaves its unnamed portal
// open with a registered snapshot until the transaction's next statement, so the idle hold would
// keep an xmin, and every CREATE INDEX CONCURRENTLY on the database (B's and H's meaning vector and
// search index builds) would wait on the hold in its wait for older snapshots, under its 5-minute
// lock_timeout.
func (l *identifierPGSweepLock) mark() (identifierSweepMark, error) {
	if l.tx == nil {
		return identifierSweepMark{}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), identifierSweepHoldBound)
	defer cancel()
	m := identifierSweepMark{present: true, suggestions: map[string]identifierSuggestionJudgment{}}
	if err := l.tx.QueryRow(ctx, `SELECT (SELECT event_id FROM suggestion_outcome_cursor)`, pgx.QueryExecModeSimpleProtocol).Scan(&m.cursor); err != nil {
		return identifierSweepMark{}, fmt.Errorf("read the suggestion outcome cursor: %w", err)
	}
	rows, err := l.tx.Query(ctx, `SELECT id::text, swept, outcome FROM write_suggestions`, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		return identifierSweepMark{}, fmt.Errorf("read the suggestions the sweep judges: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var judged identifierSuggestionJudgment
		if err := rows.Scan(&id, &judged.swept, &judged.outcome); err != nil {
			return identifierSweepMark{}, fmt.Errorf("read the suggestions the sweep judges: %w", err)
		}
		m.suggestions[id] = judged
	}
	if err := rows.Err(); err != nil {
		return identifierSweepMark{}, fmt.Errorf("read the suggestions the sweep judges: %w", err)
	}
	return m, nil
}

func (l *identifierPGSweepLock) release() error {
	ctx, cancel := context.WithTimeout(context.Background(), identifierSweepHoldBound)
	defer cancel()
	var err error
	if l.tx != nil {
		err = l.tx.Commit(ctx)
	}
	return errors.Join(err, l.conn.Close(ctx))
}

// identifierTakeSweepHold takes the hold on the database at databaseURL for the window labelled
// label, opening its lock there (identifierOpenSweepLock), and reads the mark of the related checks
// deferred on it (identifierMarkDeferredTerms), or answers nil where another window's hold is taken
// there (identifierSweepHoldRegistry.takeFor). Where the mark cannot be read it releases the hold and
// answers nil, so no later window takes the stale hold for its own.
func identifierTakeSweepHold(t identifierAgentRelayCase, databaseURL, label string) (*identifierSweepHold, error) {
	key, err := identifierSweepHoldKey(databaseURL)
	if err != nil {
		return nil, err
	}
	hold, err := identifierSweepHolds.takeFor(t, key, label, func() (identifierSweepLock, error) {
		return identifierOpenSweepLock(databaseURL)
	})
	if hold == nil || err != nil {
		return hold, err
	}
	if hold.terms, err = identifierMarkDeferredTerms(databaseURL, label); err != nil {
		return nil, errors.Join(fmt.Errorf("read the deferred related checks' term statistics as the window %q opened: %w", label, err), identifierSweepHolds.release(hold))
	}
	return hold, nil
}

// takeFor is take, and releases what it took as t ends where the window has not by then, so a
// failed or abandoned window leaves no hold taken.
func (r *identifierSweepHoldRegistry) takeFor(t identifierAgentRelayCase, key, label string, open func() (identifierSweepLock, error)) (*identifierSweepHold, error) {
	hold, err := r.take(key, label, open)
	if hold != nil {
		t.Cleanup(func() { r.releaseFor(t, hold) })
	}
	return hold, err
}

// releaseFor releases hold (release) and fails t where the sweep wrote inside the window or the
// release failed.
func (r *identifierSweepHoldRegistry) releaseFor(t identifierAgentRelayCase, hold *identifierSweepHold) {
	if err := r.release(hold); err != nil {
		t.Errorf("%v", err)
	}
}

// identifierReleaseSweepHold is releaseFor on the run's holds.
func identifierReleaseSweepHold(t identifierAgentRelayCase, hold *identifierSweepHold) {
	identifierSweepHolds.releaseFor(t, hold)
}

// identifierHeldWindowRefusal is the failure of the window labelled label where it opens with no
// hold of the sweep taken on its database (held false); nil where one is.
func identifierHeldWindowRefusal(label string, held bool) error {
	if held {
		return nil
	}
	return fmt.Errorf("window %q opened without the hold of the suggestion outcome sweep", label)
}

// identifierWindowReadiness is how a window is readied on a stack: settle settles the stack, hold
// takes the hold of the suggestion outcome sweep on its database (identifierTakeSweepHold), owed
// reads what the sweep has yet to do (suggestionsOwed), logOwed logs it (logSuggestionDrain) and now
// reads the clock. nested is whether the window opens inside another window open on its database.
type identifierWindowReadiness struct {
	nested  bool
	settle  func(label string) error
	hold    func(label string) (*identifierSweepHold, error)
	owed    func() (identifierOwed, error)
	logOwed func(label string, owed identifierOwed, err error)
	now     func() time.Time
}

// ready settles the stack, takes the hold and logs what the sweep had yet to do then, which the
// hold keeps it from doing until the window has closed. It answers the hold it took, nil where
// another window's hold is taken on the database already, and when it took it, from which the
// window's span counts (identifierWindowSpan), or what kept it from taking it. A nested window only
// settles, and answers the zero time: the outer window's hold holds it.
func (r identifierWindowReadiness) ready(label string) (*identifierSweepHold, time.Time, error) {
	if err := r.settle(label); err != nil {
		return nil, time.Time{}, err
	}
	if r.nested {
		return nil, time.Time{}, nil
	}
	hold, err := r.hold(label)
	if err != nil {
		return nil, time.Time{}, err
	}
	readyAt := r.now()
	owed, err := r.owed()
	r.logOwed(label, owed, err)
	return hold, readyAt, nil
}

// windowReadiness readies windows on s, settling it with settle.
func (s *identifierRoleStack) windowReadiness(t *testing.T, settle func(t *testing.T, label string)) identifierWindowReadiness {
	return identifierWindowReadiness{
		settle: func(label string) error {
			settle(t, label)
			return nil
		},
		hold: func(label string) (*identifierSweepHold, error) {
			return identifierTakeSweepHold(t, s.DatabaseURL, label)
		},
		owed: func() (identifierOwed, error) { return s.suggestionsOwed(context.Background()) },
		logOwed: func(label string, owed identifierOwed, err error) {
			s.logSuggestionDrain(t, label, owed, err)
		},
		now: time.Now,
	}
}

// openWindow is openWindowWithin for a window of identifierWindowSpanBound.
func (s *identifierRoleStack) openWindow(t *testing.T, label string) {
	t.Helper()
	s.openWindowWithin(t, label, identifierWindowSpanBound)
}

// openWindowWithin readies the stack for a probe's window bounded at bound, whose before snapshot
// follows it: it settles the stack (quiesceFor, with the lead of a window of bound) and takes the
// hold of the suggestion outcome sweep on its database (identifierWindowReadiness), which the
// window's closing snapshot releases (captureEffectSnapshot), and readies the next window of each
// stack serving the database (heldWindows). A settle waits for no pass of the sweep: the hold keeps
// every pass out of the window. It first releases the hold of a window s readied before and never
// closed, and abandons this one as t ends where it has not closed by then, releasing its hold.
func (s *identifierRoleStack) openWindowWithin(t *testing.T, label string, bound time.Duration) {
	t.Helper()
	s.windowMu.Lock()
	prior := s.window.abandon(s.window.readyAt)
	s.windowMu.Unlock()
	identifierReleaseSweepHold(t, prior)
	hold, readyAt, err := s.windowReadiness(t, func(t *testing.T, label string) { s.quiesceFor(t, label, bound) }).ready(label)
	if err != nil {
		t.Fatalf("%s %s: %v", s.Role, label, err)
	}
	s.heldWindows(label, readyAt, bound, hold)
	t.Cleanup(func() {
		s.windowMu.Lock()
		left := s.window.abandon(readyAt)
		s.windowMu.Unlock()
		identifierReleaseSweepHold(t, left)
	})
}

// windowOpenOnDatabase reports whether a window is open on s or on another stack serving its
// database (identifierWindowState.open).
func (s *identifierRoleStack) windowOpenOnDatabase() bool {
	for _, each := range identifierStacksOnDatabaseOf(s) {
		each.windowMu.Lock()
		open := each.window.open()
		each.windowMu.Unlock()
		if open {
			return true
		}
	}
	return false
}

// heldWindows readies the next window, labelled label and bounded at bound from readyAt, of s with
// the hold its opener took, and of each other stack serving its database
// (identifierStacksOnDatabaseOf) whose window is not open, with none: the database has one sweep,
// which the hold holds for each of them.
func (s *identifierRoleStack) heldWindows(label string, readyAt time.Time, bound time.Duration, hold *identifierSweepHold) {
	for _, each := range identifierStacksOnDatabaseOf(s) {
		each.windowMu.Lock()
		switch {
		case each == s:
			each.window.ready(label, readyAt, bound, hold)
		case !each.window.open():
			each.window.ready(label, readyAt, bound, nil)
		}
		each.windowMu.Unlock()
	}
}

// identifierStacksOnDatabaseOf is s and each other stack registered (registerR4WindowStack) on the
// database s serves.
func identifierStacksOnDatabaseOf(s *identifierRoleStack) []*identifierRoleStack {
	r4WindowStacksMu.Lock()
	stacks := slices.Collect(maps.Values(r4WindowStacks))
	r4WindowStacksMu.Unlock()
	if !slices.Contains(stacks, s) {
		stacks = append(stacks, s)
	}
	return slices.DeleteFunc(stacks, func(each *identifierRoleStack) bool { return each.DatabaseURL != s.DatabaseURL })
}

// identifierStackOfPool is the stack registered on pool (registerR4WindowStack), nil for a pool no
// stack is registered on.
func identifierStackOfPool(pool *pgxpool.Pool) *identifierRoleStack {
	r4WindowStacksMu.Lock()
	defer r4WindowStacksMu.Unlock()
	return r4WindowStacks[pool]
}

// identifierWindowState is where a stack stands among its probes' windows. An opener (openWindow)
// readies the next window, from readyAt, once the hold of the suggestion outcome sweep is taken on
// the stack's database: the first snapshot after it opens the window, and the second closes it and
// releases the hold the window's opener took on this stack (hold, nil where it took none).
type identifierWindowState struct {
	readied   bool
	label     string
	readyAt   time.Time
	bound     time.Duration
	hold      *identifierSweepHold
	snapshots int
}

// identifierWindowSpan is how long the window labelled label lasted, from when its opener took the
// hold (identifierWindowReadiness) to when its closing snapshot began, beside its bound.
type identifierWindowSpan struct {
	label       string
	span, bound time.Duration
}

// ready readies the next window, labelled label and bounded at bound, from readyAt, with the hold
// its opener took.
func (w *identifierWindowState) ready(label string, readyAt time.Time, bound time.Duration, hold *identifierSweepHold) {
	*w = identifierWindowState{readied: true, label: label, readyAt: readyAt, bound: bound, hold: hold}
}

// holdFor answers whether a hold of the sweep is taken on the stack's database for the snapshot
// about to begin, where held is whether one is now. A window another stack's opener readied with no
// hold of its own (heldWindows) and that opens after that opener's window released the hold takes
// it with take first and releases it at its own close, from which its span counts; its before
// snapshot follows the take, so no pass of the sweep can land between its two snapshots. Any other
// window keeps held as it is, so a window no opener readied, or an opener's whose hold was lost,
// still fails at its snapshot.
func (w *identifierWindowState) holdFor(held bool, take func(label string) (*identifierSweepHold, error), now func() time.Time) (bool, error) {
	if held || !w.readied || w.snapshots != 0 || w.hold != nil {
		return held, nil
	}
	hold, err := take(w.label)
	if err != nil || hold == nil {
		return held, err
	}
	w.hold, w.readyAt = hold, now()
	return true, nil
}

// open reports whether a readied window is open: its opening snapshot read, its closing one not.
func (w *identifierWindowState) open() bool {
	return w.readied && w.snapshots == 1
}

// abandon leaves the window readied at readyAt, closed or not, and answers the hold it took and has
// not released, for its release; nil where another opener has readied the stack since.
func (w *identifierWindowState) abandon(readyAt time.Time) *identifierSweepHold {
	if !w.readied || !w.readyAt.Equal(readyAt) {
		return nil
	}
	hold := w.hold
	*w = identifierWindowState{}
	return hold
}

// snapshot records a snapshot begun at at, where held is whether a hold of the sweep is taken on the
// stack's database then. The first snapshot after an opener readied the window opens it, and fails
// where no hold is taken (identifierHeldWindowRefusal); the second closes it, and answers its span
// and the hold the window took, for its release. Any other snapshot opens a window no opener
// readied, without the hold, and fails.
func (w *identifierWindowState) snapshot(at time.Time, held bool) (*identifierWindowSpan, *identifierSweepHold, error) {
	switch {
	case w.readied && w.snapshots == 0:
		if err := identifierHeldWindowRefusal(w.label, held); err != nil {
			return nil, nil, err
		}
		w.snapshots = 1
		return nil, nil, nil
	case w.readied && w.snapshots == 1:
		w.snapshots = 2
		hold := w.hold
		w.hold = nil
		return &identifierWindowSpan{label: w.label, span: at.Sub(w.readyAt), bound: w.bound}, hold, nil
	case w.readied:
		return nil, nil, fmt.Errorf("a snapshot after the window %q closed opens a window no opener readied, without the hold of the suggestion outcome sweep (openWindow)", w.label)
	}
	return nil, nil, errors.New("a snapshot opens a window no opener readied, without the hold of the suggestion outcome sweep (openWindow)")
}

// logWindowSpan logs a window's span on a line prefixed "window-span:", beside its bound.
func (s *identifierRoleStack) logWindowSpan(t testing.TB, span identifierWindowSpan) {
	t.Logf("window-span: role=%s case=%s label=%q span=%s bound=%s", s.Role, t.Name(), span.label, span.span.Round(time.Millisecond), span.bound)
}

// quiesceResult waits for the stack's background writers to settle, the search coverage fold among
// them, which a write's triggers give work (search_coverage_deltas emptied, its completion), and
// the workers a request's writes start whose tables a case compares: the search index
// (identifierSearchIndexBusy), the keyword fill (identifierKeywordFillBusy), the term statistics
// refresh (identifierTermStatsRefreshBusy) and the display tree store a committed write hands to
// a goroutine of its own (identifierDisplayTreeStoreBusy). It waits for the Legion facts loop's
// events cursor to pass the newest event too (identifierLegionFactsBusy), as for the keyword
// fill's: the table guard holds both cursors at or past every event a window wrote
// (identifierCursorViolations). It waits too for the check states settler of B and H to settle
// each mark due (identifierCheckStatesOwedBusy), and for the kept backlink counts' worker of B and
// H to leave no mark, no pending row and no ask without a count (identifierKeptCountsOwed), each
// fact its own kind of wait. Once those have settled it waits for the keyword
// spec vector pass to mark each issue version that a version the keyword fill wrote replaced
// (identifierAwaitSpecVectors). It also waits for a listener_ready report
// (identifierListenerReadyOwed), a document compaction the stack's serving process will make
// (identifierCompactionOwed, over compactionReading, which first notes on that process's queue each
// document no queue of it may hold, identifierCompactionToNote) and the lapse of the sign-in confirmation of
// the person the stack signed in as (signInConfirmationBusy) due within readyLead, which its caller takes
// from its place (identifierSettleReadyLead); a readyLead of 0, a settle's inside an open window,
// waits for none of these three. A compaction it waits for has bounds of its own
// (identifierCompactionWait), which fail the settle naming the document, so the time it waits on
// compactions alone counts against no other kind's deadline, and every other kind's counts in full
// (identifierSettleBudget). It waits for no pass of the suggestion outcome sweep, whose writes would
// land in the window a settle closes: a window's hold keeps every pass out (openWindow). It adds to
// waits, where waits is not nil, how long it held for each kind of work it found busy
// (identifierSettleWaits), and as compaction_alone how long a document compaction was the only work
// it held for, the time compactions added to it, and to kept, where kept is not nil, the kept
// backlink counts' work its first check found owed and how long it waited for that work
// (identifierKeptCountsSettle). A ctx that ends first fails it naming what was
// still busy. Where leaveHeldCopies holds, the closing settle of a capture, it waits for no copy the
// listener holds for its session's own consumer (identifierDurableBusy), which the capture waits
// for after its closing snapshot (heldWakeGap). It first fails, naming the ask, its case and the
// event, where an ask a case saw a rewrite run of end was edited after the first quiesce that
// ended past that run (lateRewriteEdits), and as it ends it marks each run recorded since with the
// newest event (closeRewriteRuns). Once every other kind holds, it reads whether the
// decisions step owes a node backfill (identifierNodeBackfillOwed), whose rows a write leaves to
// that step's next tick, and while one is owed waits for it as for any other kind, within
// identifierNodeBackfillBound, then reads every kind once more, since the backfill's writes can
// start work of their own. A coverage fold it finds busy may take identifierCoverageFoldBound.
// Where step is not nil, the settle closes the window of a write, a request's (closingSettle) or a
// step's (awaitContinuations), and also waits for the work that write owes (identifierStepWork).
// Both read this one list, so a kind added here is waited for by both.
func (s *identifierRoleStack) quiesceResult(ctx context.Context, label string, strict bool, readyLead time.Duration, waits identifierSettleWaits, kept *identifierKeptCountsSettle, leaveHeldCopies bool, step *identifierStepWork) (err error) {
	if s == nil || s.Pool == nil || s.stopped {
		return fmt.Errorf("quiesce unavailable stack")
	}
	if kept != nil {
		*kept = identifierKeptCountsSettle{}
	}
	var hasCommentDeliveries, hasMessageDeliveries, hasFallbackCopies, hasDutyHolds bool
	for _, table := range []struct {
		name string
		has  *bool
	}{
		{"comment_deliveries", &hasCommentDeliveries},
		{"message_deliveries", &hasMessageDeliveries},
		{"comment_fallback_copies", &hasFallbackCopies},
		{"duty_holds", &hasDutyHolds},
	} {
		err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = $1)`, table.name).Scan(table.has)
		if strict && err != nil {
			return fmt.Errorf("%s quiesce (%s) check %s table: %w", s.Role, label, table.name, err)
		}
	}

	var hasEvents, hasSettlements, hasArtifactDeletions, hasAskRewrites bool
	if err := s.Pool.QueryRow(ctx, `SELECT to_regclass('public.events') IS NOT NULL`).Scan(&hasEvents); err != nil {
		return fmt.Errorf("%s quiesce (%s) check events table: %w", s.Role, label, err)
	}
	if hasEvents {
		late, _, readErr := s.lateRewriteEdits(ctx)
		if readErr != nil {
			return fmt.Errorf("%s quiesce (%s): %w", s.Role, label, readErr)
		}
		if len(late) > 0 {
			return fmt.Errorf("%s quiesce (%s): %s", s.Role, label, strings.Join(late, "; "))
		}
		defer func() {
			if err == nil {
				err = s.closeRewriteRuns(ctx, label)
			}
		}()
	}
	if err := s.Pool.QueryRow(ctx, `SELECT to_regclass('public.doc_settlements_pending') IS NOT NULL`).Scan(&hasSettlements); err != nil {
		return fmt.Errorf("%s quiesce (%s) check settlement table: %w", s.Role, label, err)
	}
	if hasSettlements {
		if err := s.Pool.QueryRow(ctx, `SELECT to_regclass('public.artifact_deletions') IS NOT NULL`).Scan(&hasArtifactDeletions); err != nil {
			return fmt.Errorf("%s quiesce (%s) check artifact_deletions table: %w", s.Role, label, err)
		}
	}
	if err := s.Pool.QueryRow(ctx, `SELECT to_regclass('public.ask_rewrites') IS NOT NULL`).Scan(&hasAskRewrites); err != nil {
		return fmt.Errorf("%s quiesce (%s) check ask_rewrites table: %w", s.Role, label, err)
	}
	var hasCoverageDeltas, hasSearchItemsQueue, hasKeywordFill, hasFactsCursor, hasTermStats, hasTextTrees, hasCheckStatesOwed, hasSpecMarks, hasKeptCounts, hasServerProcesses bool
	if err := s.Pool.QueryRow(ctx, `SELECT to_regclass('public.search_coverage_deltas') IS NOT NULL,
		to_regclass('public.search_items_queue') IS NOT NULL, to_regclass('public.search_text_versions_fill') IS NOT NULL, to_regclass('public.issue_facts_cursor') IS NOT NULL,
		to_regclass('public.search_term_totals') IS NOT NULL, to_regclass('public.text_trees') IS NOT NULL,
		to_regclass('public.check_states_owed') IS NOT NULL, to_regclass('public.search_text_versions_spec') IS NOT NULL,
		to_regclass('public.backlink_marks') IS NOT NULL, to_regclass('public.server_processes') IS NOT NULL`).
		Scan(&hasCoverageDeltas, &hasSearchItemsQueue, &hasKeywordFill, &hasFactsCursor, &hasTermStats, &hasTextTrees, &hasCheckStatesOwed, &hasSpecMarks, &hasKeptCounts, &hasServerProcesses); err != nil {
		return fmt.Errorf("%s quiesce (%s) check worker tables: %w", s.Role, label, err)
	}
	start := time.Now()
	deadline := start.Add(20 * time.Second)
	var compactions *identifierCompactionWait
	var serving time.Time
	if readyLead > 0 {
		compactions = newIdentifierCompactionWait(readyLead)
		var err error
		if serving, err = s.servingSince(); err != nil {
			return fmt.Errorf("%s quiesce (%s): %w", s.Role, label, err)
		}
	}
	var busy []string
	kinds := map[string]bool{}
	mark := func(kind, reason string) {
		busy = append(busy, reason)
		kinds[kind] = true
	}
	budget := identifierSettleBudget{polled: start}
	backfilling := false
	for {
		busy = busy[:0]
		clear(kinds)
		keptOwed := false
		if hasAskRewrites {
			// POST /api/v{1,2}/asks/{id}/rewrites returns 202 and finishes asynchronously: the run writes ask.edited or ask.rewrite_failed
			// when its model call ends, and the row leaves 'rewriting' (api/ask_rewrite.go:28-53, :341-446, :772-791 at B and H); a refine
			// from an answer to the side question within sideQuestionWait (60s, api/rewrite_define.go:13) writes a second ask.edited later.
			var rewriting int
			if err := s.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM ask_rewrites WHERE state = 'rewriting'`).Scan(&rewriting); err != nil {
				return fmt.Errorf("%s quiesce (%s) check ask_rewrites: %w", s.Role, label, err)
			}
			if rewriting > 0 {
				if rewriteDeadline := start.Add(90 * time.Second); rewriteDeadline.After(deadline) {
					deadline = rewriteDeadline
				}
				mark("ask_rewrite", fmt.Sprintf("ask_rewrites(rewriting: %d)", rewriting))
			}
		}
		if hasSettlements {
			// Live edits and restores arm a 2s settle timer (DefaultSettle, docs/service.go:60)
			// that clears doc_settlements_pending. RebuildDocument writes doc_settlements_pending
			// via recordLatestEditSource (docs/rebuild.go:299 at W, :220 at B and H) without arming a timer; because
			// holdIdleDuties holds settlement-resumption, rows older than 5s cannot wake mid-case.
			var pending int
			var oldest *time.Time
			settlementQuery := `SELECT count(*), min(marked_at) FROM doc_settlements_pending WHERE marked_at > now() - interval '5 seconds'`
			if hasArtifactDeletions {
				settlementQuery = `
				SELECT count(*), min(p.marked_at) FROM doc_settlements_pending p
				WHERE p.marked_at > now() - interval '5 seconds'
				  AND NOT EXISTS (SELECT FROM artifact_deletions d
					WHERE d.artifact_id = p.artifact_id AND d.deleted_at IS NOT NULL)`
			}
			if err := s.Pool.QueryRow(ctx, settlementQuery).Scan(&pending, &oldest); err != nil {
				return fmt.Errorf("%s quiesce (%s) check settlements: %w", s.Role, label, err)
			}
			if pending != 0 {
				mark("settlement", fmt.Sprintf("doc_settlements_pending(live documents: %d oldest_marked_at=%v settle_delay=2s)", pending, oldest))
			}
			var activeSettle int
			if err := s.Pool.QueryRow(ctx, `
				SELECT COUNT(*) FROM pg_stat_activity
				WHERE datname = current_database()
				  AND pid <> pg_backend_pid()
				  AND state <> 'idle'
				  AND query ILIKE '%doc_settlements_pending%'`).Scan(&activeSettle); err != nil {
				return fmt.Errorf("%s quiesce (%s) check active settlement queries: %w", s.Role, label, err)
			}
			if activeSettle > 0 {
				mark("settlement", fmt.Sprintf("doc_settlements_pending(active queries: %d)", activeSettle))
			}
			if step != nil && step.settling != nil {
				var pendingDocs []string
				if err := s.Pool.QueryRow(ctx, `SELECT coalesce(array_agg(artifact_id::text), '{}') FROM doc_settlements_pending`).Scan(&pendingDocs); err != nil {
					return fmt.Errorf("%s quiesce (%s) read the documents pending settlement: %w", s.Role, label, err)
				}
				for _, artifact := range pendingDocs {
					step.settling[artifact] = true
				}
			}
		}
		if !s.natsDisabled && hasEvents {
			// The outbox (internal/dispatch/outbox/batch_read.go readBatchSQL) publishes every
			// non-pending event that is fresh or due again, whatever its notify column. An event
			// backing off until a later next_attempt_at is left out, so that a case that makes one
			// does not hang this settle; a retry of it inside a later window is a write that window's
			// snapshot diff reports as unexplained. An R4 window's end waits for such an event instead
			// (r4SettleRules), since its poll is that window's only exit.
			var unpublished int
			if err := s.Pool.QueryRow(ctx, `
				SELECT COUNT(*) FROM events
				WHERE published_at IS NULL
				  AND (next_attempt_at IS NULL OR next_attempt_at <= now())
				  AND (payload ->> 'pending') IS DISTINCT FROM 'true'`).Scan(&unpublished); err != nil {
				return fmt.Errorf("%s quiesce (%s) check events: %w", s.Role, label, err)
			}
			if unpublished > 0 {
				mark("outbox", fmt.Sprintf("events(unpublished due non-pending rows: %d)", unpublished))
			}
		}
		if hasCommentDeliveries {
			var pending int
			if err := s.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM comment_deliveries WHERE state = 'pending'`).Scan(&pending); err != nil {
				return fmt.Errorf("%s quiesce (%s) check comment_deliveries: %w", s.Role, label, err)
			}
			if pending > 0 {
				mark("comment_delivery", fmt.Sprintf("comment_deliveries(pending: %d)", pending))
			}
		}
		if hasMessageDeliveries {
			var pending int
			if err := s.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM message_deliveries WHERE state = 'pending'`).Scan(&pending); err != nil {
				return fmt.Errorf("%s quiesce (%s) check message_deliveries: %w", s.Role, label, err)
			}
			if pending > 0 {
				mark("message_delivery", fmt.Sprintf("message_deliveries(pending: %d)", pending))
			}
		}
		if !s.natsDisabled && hasFallbackCopies {
			var unsettled int
			if err := s.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM comment_fallback_copies WHERE settled_at IS NULL`).Scan(&unsettled); err != nil {
				return fmt.Errorf("%s quiesce (%s) check comment_fallback_copies: %w", s.Role, label, err)
			}
			if unsettled > 0 {
				mark("fallback_copy", fmt.Sprintf("comment_fallback_copies(unsettled: %d)", unsettled))
			}
		}
		if !s.natsDisabled && hasDutyHolds {
			var activeOutboxTx int
			if err := s.Pool.QueryRow(ctx, `
				SELECT COUNT(*) FROM pg_stat_activity
				WHERE datname = current_database()
				  AND pid <> pg_backend_pid()
				  AND state <> 'idle'
				  AND (query ILIKE '%duty_holds%' OR query ILIKE '%published_at%' OR query ILIKE '%comment_deliveries%' OR query ILIKE '%message_deliveries%')`).Scan(&activeOutboxTx); err != nil {
				return fmt.Errorf("%s quiesce (%s) check active outbox/delivery queries: %w", s.Role, label, err)
			}
			if activeOutboxTx > 0 {
				mark("outbox_query", fmt.Sprintf("outbox/delivery active queries: %d", activeOutboxTx))
			}
		}
		if s.Probes != nil && s.Probes.GitHubRequests != nil {
			if started, finished := s.Probes.GitHubRequests.Load(), int64(len(s.Probes.GitHubCalls())); started != finished {
				mark("github_call", fmt.Sprintf("GitHub calls(in flight: %d)", started-finished))
			}
		}
		if s.Probes != nil && s.Probes.ListenerDurable != "" {
			info, err := s.Probes.NATSJetStream.ConsumerInfo(bus.Stream, s.Probes.ListenerDurable, natsgo.Context(ctx))
			if err != nil {
				return fmt.Errorf("%s quiesce (%s) read listener durable %s: %w", s.Role, label, s.Probes.ListenerDurable, err)
			}
			held := 0
			if leaveHeldCopies && (info.NumPending != 0 || info.NumAckPending != 0) {
				_, copies, err := r4ListenerCopiesPending(ctx, s.Probes.NATSJetStream, s.Probes.ListenerDurable)
				if err != nil {
					return fmt.Errorf("%s quiesce (%s): %w", s.Role, label, err)
				}
				held = len(copies)
			}
			if identifierDurableBusy(info.NumPending, uint64(info.NumAckPending), held) {
				mark("listener_durable", fmt.Sprintf("listener durable %s(pending=%d ack_pending=%d held=%d)", info.Name, info.NumPending, info.NumAckPending, held))
			}
		}
		if until, readyAt, readyCount, owed := s.listenerReadyDue(time.Now(), readyLead); owed {
			if readyDeadline := readyAt.Add(idRefListenerReadyInterval + 15*time.Second); readyDeadline.After(deadline) {
				deadline = readyDeadline
			}
			mark("listener_ready", fmt.Sprintf("listener_ready heartbeat due in %s (count=%d)", until.Round(time.Millisecond), readyCount))
		}
		if readyLead > 0 {
			reason, lapse, err := s.signInConfirmationBusy(ctx, readyLead)
			if err != nil {
				return fmt.Errorf("%s quiesce (%s) read the person's sign-in confirmation: %w", s.Role, label, err)
			}
			if reason != "" {
				if lapseDeadline := time.Now().Add(max(lapse, 0) + identifierAgentRelayRefreshGrace); lapseDeadline.After(deadline) {
					deadline = lapseDeadline
				}
				mark("sign_in_confirmation", reason)
			}
		}
		if compactions != nil {
			due, err := s.compactionReading(ctx, serving, readyLead)
			if err != nil {
				return fmt.Errorf("%s quiesce (%s) check document compactions: %w", s.Role, label, err)
			}
			owed, err := compactions.observe(time.Now(), due)
			if err != nil {
				return fmt.Errorf("%s quiesce (%s): %w", s.Role, label, err)
			}
			for _, reason := range owed {
				mark("compaction", reason)
			}
		}
		if hasCoverageDeltas {
			var deltas int
			if err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM search_coverage_deltas`).Scan(&deltas); err != nil {
				return fmt.Errorf("%s quiesce (%s) check search coverage deltas: %w", s.Role, label, err)
			}
			if deltas > 0 {
				if foldDeadline := start.Add(identifierCoverageFoldBound); foldDeadline.After(deadline) {
					deadline = foldDeadline
				}
				mark("coverage_fold", fmt.Sprintf("search coverage deltas the fold has not moved: %d", deltas))
			}
		}
		if hasSearchItemsQueue {
			var queued int
			if err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM search_items_queue`).Scan(&queued); err != nil {
				return fmt.Errorf("%s quiesce (%s) check the search index queue: %w", s.Role, label, err)
			}
			if reason, owed := identifierSearchIndexBusy(queued); owed {
				mark("search_index", reason)
			}
		}
		if hasKeywordFill {
			var runs bool
			var position, newest int64
			if err := s.Pool.QueryRow(ctx, `
				SELECT EXISTS (SELECT FROM search_text_versions_fill WHERE id = 1),
				       coalesce((SELECT event_id FROM search_text_versions_fill WHERE id = 1), 0),
				       coalesce((SELECT max(id) FROM events), 0)`).Scan(&runs, &position, &newest); err != nil {
				return fmt.Errorf("%s quiesce (%s) check the keyword fill's cursor: %w", s.Role, label, err)
			}
			if reason, owed := identifierKeywordFillBusy(runs, position, newest); owed {
				if fillDeadline := start.Add(identifierKeywordFillBound); fillDeadline.After(deadline) {
					deadline = fillDeadline
				}
				mark("keyword_fill", reason)
			}
		}
		if hasFactsCursor {
			var runs bool
			var position, newest int64
			if err := s.Pool.QueryRow(ctx, `
				SELECT EXISTS (SELECT FROM issue_facts_cursor WHERE name = 'events'),
				       coalesce((SELECT position FROM issue_facts_cursor WHERE name = 'events'), 0),
				       coalesce((SELECT max(id) FROM events), 0)`).Scan(&runs, &position, &newest); err != nil {
				return fmt.Errorf("%s quiesce (%s) check the Legion facts loop's events cursor: %w", s.Role, label, err)
			}
			if reason, owed := identifierLegionFactsBusy(runs, position, newest); owed {
				if factsDeadline := start.Add(identifierLegionFactsBound); factsDeadline.After(deadline) {
					deadline = factsDeadline
				}
				mark("legion_facts", reason)
			}
		}
		var dueMarks int
		if hasCheckStatesOwed {
			if err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM check_states_owed WHERE due_at <= now()`).Scan(&dueMarks); err != nil {
				return fmt.Errorf("%s quiesce (%s) check the check states settler's due marks: %w", s.Role, label, err)
			}
		}
		if reason, owed := identifierCheckStatesOwedBusy(hasCheckStatesOwed, dueMarks); owed {
			mark("check_states", reason)
		}
		if hasKeptCounts {
			var marks, pending, uncounted int
			if err := s.Pool.QueryRow(ctx, identifierKeptCountsOwedQuery).Scan(&marks, &pending, &uncounted); err != nil {
				return fmt.Errorf("%s quiesce (%s) check the kept backlink counts' work owed: %w", s.Role, label, err)
			}
			if kept != nil && !kept.read {
				kept.read, kept.marks, kept.pending, kept.uncounted = true, marks, pending, uncounted
			}
			if owed, reason := identifierKeptCountsOwed(true, marks, pending, uncounted); len(owed) > 0 {
				keptOwed = true
				busy = append(busy, reason)
				for _, kind := range owed {
					kinds[kind] = true
				}
			}
		}
		if hasTermStats {
			var active int
			if err := s.Pool.QueryRow(ctx, `
				SELECT COUNT(*) FROM pg_stat_activity
				WHERE datname = current_database()
				  AND pid <> pg_backend_pid()
				  AND state <> 'idle'
				  AND (query ILIKE '%search_term_totals%' OR query ILIKE '%search_term_stats%')`).Scan(&active); err != nil {
				return fmt.Errorf("%s quiesce (%s) check active term statistics queries: %w", s.Role, label, err)
			}
			if reason, owed := identifierTermStatsRefreshBusy(active); owed {
				mark("term_stats", reason)
			}
		}
		if step != nil && step.termStats != nil {
			reason, owed, err := step.poll(ctx, start, &deadline)
			if err != nil {
				return fmt.Errorf("%s quiesce (%s): %w", s.Role, label, err)
			}
			if owed {
				mark("term_stats", reason)
			}
		}
		if hasTextTrees {
			var active int
			if err := s.Pool.QueryRow(ctx, `
				SELECT COUNT(*) FROM pg_stat_activity
				WHERE datname = current_database()
				  AND pid <> pg_backend_pid()
				  AND state <> 'idle'
				  AND query ILIKE '%text_trees%'`).Scan(&active); err != nil {
				return fmt.Errorf("%s quiesce (%s) check active display tree stores: %w", s.Role, label, err)
			}
			if reason, owed := identifierDisplayTreeStoreBusy(active); owed {
				mark("display_tree", reason)
			}
		}
		if len(busy) == 0 && hasServerProcesses {
			reason, owed, err := identifierNodeBackfillOwed(ctx, s.Pool)
			if err != nil {
				return fmt.Errorf("%s quiesce (%s) read the node backfill the decisions step owes: %w", s.Role, label, err)
			}
			if owed {
				if backfillDeadline := start.Add(identifierNodeBackfillBound); backfillDeadline.After(deadline) {
					deadline = backfillDeadline
				}
				mark("node_backfill", reason)
			}
			if identifierBackfillReadAgain(owed, &backfilling) {
				continue
			}
		}
		if len(busy) == 0 {
			break
		}
		now := time.Now()
		if kept != nil && keptOwed {
			kept.waited += now.Sub(budget.polled)
		}
		if waits != nil {
			for kind := range kinds {
				waits[kind] += now.Sub(budget.polled)
			}
			if identifierCompactionAlone(kinds) {
				waits["compaction_alone"] += now.Sub(budget.polled)
			}
		}
		if budget.spent(now, deadline, kinds) {
			return fmt.Errorf("%s quiesce (%s) timed out after %s; still busy: %s", s.Role, label, time.Since(start).Round(time.Millisecond), strings.Join(busy, "; "))
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s quiesce (%s) ended after %s: %w; still busy: %s", s.Role, label, time.Since(start).Round(time.Millisecond), ctx.Err(), strings.Join(busy, "; "))
		case <-time.After(25 * time.Millisecond):
		}
	}
	if !hasSpecMarks {
		return nil
	}
	left, err := identifierSpecVectorLeftOf(s.Input)
	if err != nil {
		return fmt.Errorf("%s quiesce (%s): %w", s.Role, label, err)
	}
	owedQuery := identifierSpecVectorsOwedQuery(left)
	waited, err := identifierAwaitSpecVectors(ctx, func(ctx context.Context) (int, error) {
		var owed int
		err := s.Pool.QueryRow(ctx, owedQuery).Scan(&owed)
		return owed, err
	}, identifierSpecVectorBound, 25*time.Millisecond)
	if waits != nil && waited > 0 {
		waits["spec_vectors"] += waited
	}
	if err != nil {
		return fmt.Errorf("%s quiesce (%s): %w", s.Role, label, err)
	}
	return nil
}

// identifierRewriteRun is an ask's rewrite run whose end a case saw (actRowHoldRewrite): the ask,
// the case, and the newest event when the first quiesce that ended past the run ended, once one
// has (closed). B's run refines an applied rewrite with a second, quiet ask.edited where the
// asking session answered its side question within sideQuestionWait (api/ask_rewrite.go:333-345
// and :567-573 at d00d0711). No case's inputs make that answer (actRowRewriteSideQuestion), so no
// quiesce waits for a refine, and an edit of the ask past the mark is one no window held.
type identifierRewriteRun struct {
	ask, caseID string
	closed      bool
	mark        int64
}

// identifierAskEdit is one ask.edited event: its id and its ask's.
type identifierAskEdit struct {
	id  int64
	ask string
}

// identifierLateRewriteEdits names each of edits whose ask is a closed run's of runs and whose id
// is above that run's mark, and answers runs without each run it named, so one late edit fails
// one check. An edit of an ask no run holds, one at or below the mark, and one of a run not yet
// closed are none.
func identifierLateRewriteEdits(runs []identifierRewriteRun, edits []identifierAskEdit) ([]string, []identifierRewriteRun) {
	var late []string
	kept := make([]identifierRewriteRun, 0, len(runs))
	for _, run := range runs {
		named := false
		for _, edit := range edits {
			if run.closed && edit.ask == run.ask && edit.id > run.mark {
				late = append(late, fmt.Sprintf("ask.edited %d of ask %s (case %s) was appended after the first quiesce that ended past the case's rewrite run, at event %d: a refine (api/ask_rewrite.go:333-345 at d00d0711) no window waited for",
					edit.id, run.ask, run.caseID, run.mark))
				named = true
			}
		}
		if !named {
			kept = append(kept, run)
		}
	}
	return late, kept
}

// recordRewriteRun keeps the rewrite run of ask whose end the case caseID saw, for the check each
// later quiesce and the stack's end make (lateRewriteEdits, endRewriteRuns).
func (s *identifierRoleStack) recordRewriteRun(ask, caseID string) {
	s.rewriteRunsMu.Lock()
	defer s.rewriteRunsMu.Unlock()
	s.rewriteRuns = append(s.rewriteRuns, identifierRewriteRun{ask: ask, caseID: caseID})
}

// lateRewriteEdits reads the ask.edited events of the stack's closed rewrite runs' asks above the
// lowest mark and answers those identifierLateRewriteEdits names, dropping their runs, and how many
// closed runs it read for.
func (s *identifierRoleStack) lateRewriteEdits(ctx context.Context) ([]string, int, error) {
	if s == nil || s.Pool == nil {
		return nil, 0, nil
	}
	s.rewriteRunsMu.Lock()
	defer s.rewriteRunsMu.Unlock()
	var asks []string
	from := int64(-1)
	for _, run := range s.rewriteRuns {
		if run.closed {
			asks = append(asks, run.ask)
			if from < 0 || run.mark < from {
				from = run.mark
			}
		}
	}
	if len(asks) == 0 {
		return nil, 0, nil
	}
	rows, err := s.Pool.Query(ctx, `SELECT id, payload->>'id' FROM events WHERE type = 'ask.edited' AND id > $1 AND payload->>'id' = ANY($2) ORDER BY id`, from, asks)
	if err != nil {
		return nil, 0, fmt.Errorf("read the rewrite runs' ask.edited events: %w", err)
	}
	edits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (identifierAskEdit, error) {
		var edit identifierAskEdit
		err := row.Scan(&edit.id, &edit.ask)
		return edit, err
	})
	if err != nil {
		return nil, 0, fmt.Errorf("read the rewrite runs' ask.edited events: %w", err)
	}
	late, kept := identifierLateRewriteEdits(s.rewriteRuns, edits)
	s.rewriteRuns = kept
	return late, len(asks), nil
}

// endRewriteRuns makes the stack's last late-edit check (lateRewriteEdits), failing t on each edit
// it names, logs how many runs it read for on a line prefixed "rewrite-runs:", and drops the runs,
// so the check is made once, by the stack's stop or by its pool's close, whichever comes first.
func (s *identifierRoleStack) endRewriteRuns(t testing.TB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	late, checked, err := s.lateRewriteEdits(ctx)
	if err != nil {
		t.Errorf("%s at its end: %v", s.Role, err)
	}
	for _, problem := range late {
		t.Errorf("%s at its end: %s", s.Role, problem)
	}
	if checked > 0 {
		t.Logf("rewrite-runs: role=%s checked=%d late=%d", s.Role, checked, len(late))
	}
	s.rewriteRunsMu.Lock()
	s.rewriteRuns = nil
	s.rewriteRunsMu.Unlock()
}

// closeRewriteRuns closes each of the stack's rewrite runs not yet closed at the newest event, as
// the quiesce label ends.
func (s *identifierRoleStack) closeRewriteRuns(ctx context.Context, label string) error {
	s.rewriteRunsMu.Lock()
	defer s.rewriteRunsMu.Unlock()
	if !slices.ContainsFunc(s.rewriteRuns, func(run identifierRewriteRun) bool { return !run.closed }) {
		return nil
	}
	var newest int64
	if err := s.Pool.QueryRow(ctx, `SELECT coalesce(max(id), 0) FROM events`).Scan(&newest); err != nil {
		return fmt.Errorf("%s quiesce (%s) read the newest event for the rewrite runs: %w", s.Role, label, err)
	}
	for i := range s.rewriteRuns {
		if !s.rewriteRuns[i].closed {
			s.rewriteRuns[i].closed, s.rewriteRuns[i].mark = true, newest
		}
	}
	return nil
}

// TestIdentifierLateRewriteEditFailsByName holds the late-edit check to its runs: an ask.edited of
// a closed run's ask above its mark fails naming the ask, the case and the event, once; an edit of
// an ask no run holds, one at or below the mark, and one of a run not yet closed pass.
func TestIdentifierLateRewriteEditFailsByName(t *testing.T) {
	t.Parallel()
	runs := []identifierRewriteRun{
		{ask: "ask-closed", caseID: "refusal-build/r02-rewrite/ordinary", closed: true, mark: 40},
		{ask: "ask-open", caseID: "refusal-build/r02-rewrite/lf"},
	}
	late, kept := identifierLateRewriteEdits(runs, []identifierAskEdit{{41, "ask-closed"}})
	if len(late) != 1 || !strings.Contains(late[0], "ask.edited 41 of ask ask-closed (case refusal-build/r02-rewrite/ordinary)") {
		t.Fatalf("a late edit of a closed run's ask must fail naming the ask, the case and the event, got %q", late)
	}
	if len(kept) != 1 || kept[0].ask != "ask-open" {
		t.Fatalf("the named run must be dropped so its edit fails once, kept %+v", kept)
	}
	if again, _ := identifierLateRewriteEdits(kept, []identifierAskEdit{{41, "ask-closed"}}); len(again) != 0 {
		t.Errorf("a named edit must fail one check, got %q", again)
	}
	for _, c := range []struct {
		name string
		edit identifierAskEdit
	}{
		{"an edit of an ask no run holds", identifierAskEdit{41, "ask-other"}},
		{"an edit at the mark", identifierAskEdit{40, "ask-closed"}},
		{"an edit below the mark", identifierAskEdit{39, "ask-closed"}},
		{"an edit of a run not yet closed", identifierAskEdit{41, "ask-open"}},
	} {
		if late, kept := identifierLateRewriteEdits(runs, []identifierAskEdit{c.edit}); len(late) != 0 || len(kept) != len(runs) {
			t.Errorf("%s must pass and keep every run, got %q and %+v", c.name, late, kept)
		}
	}
}

// identifierRewriteEndT is the TB a control runs endRewriteRuns under: it keeps each failure's text
// instead of failing the test.
type identifierRewriteEndT struct {
	testing.TB
	failures []string
}

func (r *identifierRewriteEndT) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

// TestIdentifierRewriteRunsEndCheckFailsALateEditFromEitherEnd holds the stack's last late-edit
// check (endRewriteRuns) on a stand-in database that holds an events table alone, for a run whose
// ask was edited after its closing quiesce. Run first by the cleanup the stack's start registers
// just after its pool's close, as H's and B's end, it fails the edit naming the ask, the case and
// the event, and the stop after the pool closed reads nothing and fails nothing. Run first by stop,
// as W's end, it fails the same edit by name, and the cleanup after it does nothing. A first check
// after the pool closed fails naming the read, so a late edit is never passed unread.
func TestIdentifierRewriteRunsEndCheckFailsALateEditFromEitherEnd(t *testing.T) {
	t.Parallel()
	const ask, caseID = "ask-late", "refusal-build/r02-rewrite/ordinary"
	named := "ask.edited 2 of ask " + ask + " (case " + caseID + ")"
	stack := func(t *testing.T) *identifierRoleStack {
		ctx := context.Background()
		pool, err := pgxpool.New(ctx, storetest.Empty(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		if _, err := pool.Exec(ctx, `CREATE TABLE events (id bigint PRIMARY KEY, type text NOT NULL, payload jsonb NOT NULL)`); err != nil {
			t.Fatal(err)
		}
		edit := func(id int64) {
			if _, err := pool.Exec(ctx, `INSERT INTO events VALUES ($1, 'ask.edited', jsonb_build_object('id', $2::text))`, id, ask); err != nil {
				t.Fatal(err)
			}
		}
		s := &identifierRoleStack{Role: "B", Pool: pool}
		s.recordRewriteRun(ask, caseID)
		edit(1)
		if err := s.closeRewriteRuns(ctx, "closing"); err != nil {
			t.Fatal(err)
		}
		edit(2)
		return s
	}
	for _, c := range []struct {
		name          string
		before, after func(s *identifierRoleStack)
		first         string
	}{
		{"the pool's cleanup first", func(*identifierRoleStack) {}, func(s *identifierRoleStack) { s.Pool.Close() }, named},
		{"stop first", func(*identifierRoleStack) {}, func(s *identifierRoleStack) { s.Pool.Close(); s.Pool = nil }, named},
		{"a pool closed before any check", func(s *identifierRoleStack) { s.Pool.Close() }, func(*identifierRoleStack) {}, "read the rewrite runs' ask.edited events"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := stack(t)
			first, second := &identifierRewriteEndT{TB: t}, &identifierRewriteEndT{TB: t}
			c.before(s)
			s.endRewriteRuns(first)
			c.after(s)
			s.endRewriteRuns(second)
			if len(first.failures) != 1 || !strings.Contains(first.failures[0], c.first) {
				t.Errorf("the first check must fail once naming %q, got %q", c.first, first.failures)
			}
			if len(second.failures) != 0 {
				t.Errorf("the check after the first must read nothing and fail nothing, got %q", second.failures)
			}
		})
	}
}

// identifierBackfillReadAgain reports, for a settle's poll that found every other kind quiet and
// the node backfill owed or not, whether the settle must read every kind once more before it ends,
// and keeps in backfilling whether a poll found the backfill owed since the last read again: the
// backfill's own writes can start work, such as a backlink mark, that the poll read before them.
func identifierBackfillReadAgain(owed bool, backfilling *bool) bool {
	if owed {
		*backfilling = true
		return false
	}
	again := *backfilling
	*backfilling = false
	return again
}

// identifierStepWork is the work a write owes that a settle closing its window can know only from
// the write's own window (stepWork): termStats reads whether a term-statistics refresh one of its
// related-item checks started is still owed, and what it read, and termStatsBound is the most a
// refresh takes. Where settling is not nil, each read of the settlements adds to it every document
// pending settlement then.
type identifierStepWork struct {
	termStats      func(ctx context.Context) (string, bool, error)
	termStatsBound time.Duration
	settling       map[string]bool
}

// poll reads whether the write still owes a term-statistics refresh (termStats), answers what it
// read, and moves deadline, that of a settle that began at start, to start plus termStatsBound on a
// read that finds a refresh owed where that is later.
func (w *identifierStepWork) poll(ctx context.Context, start time.Time, deadline *time.Time) (string, bool, error) {
	reason, owed, err := w.termStats(ctx)
	if err != nil || !owed {
		return reason, owed, err
	}
	if refreshDeadline := start.Add(w.termStatsBound); refreshDeadline.After(*deadline) {
		*deadline = refreshDeadline
	}
	return reason, true, nil
}

// identifierTermStatsBound is the most a term-statistics refresh takes to commit once a
// related-item check started it: SearchTermStatsInterval (api/related_terms.go:35 at B d00d0711),
// which bounds the refresh's context (:301). Every wait for a refresh holds this one bound.
const identifierTermStatsBound = 10 * time.Minute

// identifierRelatedCheckStarts classes the reason a related_checks row records by whether the
// check reached the term-statistics refresh's start (api/related_terms.go:483-487 at B d00d0711),
// as api/suggestions.go there shows it:
//   - none: blank_text, returned before the pick (:302) or for a pick that found no lexeme
//     (:374-375), which the pick answers at related_terms.go:480-482; project_unresolved (suggestions.go:294,
//     :296), before the pick; too_many_blocks (suggestions.go:139-148), a check never run; already_exists, the
//     check of a create Dispatch already holds the issue of, recorded as not run with no pick
//     (relatedCheckNotRun, suggestions.go:87-96, from api/issue_create.go:953-957 at B);
//   - starts: no reason, and each reason a check records only once it has waited for the pick
//     (suggestions.go:366-375) and the pick answered neither an error nor no lexeme: keywords_only_requested,
//     no_embedder, meaning_failed, meaning_timeout, embed_failed;
//   - ambiguous: search_failed, timeout and cancelled, which a check records before the pick
//     (:264-308), on a pick error that can come after the start (:372, related_terms.go:494-496),
//     while the pick still runs in its goroutine (suggestions.go:369), or after it (:414, :429, :433). A
//     search_failed row whose terms hold the pick's (:377-379; they start empty at :241 and :92,
//     the same at B d00d0711 and H) is the keyword stage's failure after the pick answered (:429), the
//     one search_failed site past the pick, so it started its refresh (identifierRelatedCheckClass).
var identifierRelatedCheckStarts = map[string]string{
	"":                        identifierCheckStarts,
	"keywords_only_requested": identifierCheckStarts,
	"no_embedder":             identifierCheckStarts,
	"meaning_failed":          identifierCheckStarts,
	"meaning_timeout":         identifierCheckStarts,
	"embed_failed":            identifierCheckStarts,
	"blank_text":              identifierCheckStartsNone,
	"project_unresolved":      identifierCheckStartsNone,
	"too_many_blocks":         identifierCheckStartsNone,
	"already_exists":          identifierCheckStartsNone,
	"search_failed":           identifierCheckAmbiguous,
	"timeout":                 identifierCheckAmbiguous,
	"cancelled":               identifierCheckAmbiguous,
}

const (
	identifierCheckStarts     = "starts"
	identifierCheckStartsNone = "none"
	identifierCheckAmbiguous  = "ambiguous"
)

// identifierRelatedCheck is a related_checks row: its project, its reason ("" for none), whether it
// recorded the terms a pick answered (picked), and when its check began (began: created_at less
// total_ms), from which a failure line of its project's refresh is one it may have started.
type identifierRelatedCheck struct {
	project, reason string
	picked          bool
	began           time.Time
}

// identifierRelatedCheckClass is c's class by its reason (identifierRelatedCheckStarts), but for a
// search_failed check that recorded its pick's terms, which started its refresh: its pick answered.
func identifierRelatedCheckClass(c identifierRelatedCheck) string {
	if c.reason == "search_failed" && c.picked {
		return identifierCheckStarts
	}
	return identifierRelatedCheckStarts[c.reason]
}

// identifierChecksOwed is each of checks a wait for its project's term-statistics refresh holds
// for, one that started a refresh (identifierRelatedCheckClass), and, where own is false, each whose
// record does not show whether it did (deferred). own checks are the writer's own: a check of those
// whose record does not show it fails that write by name, as its case cannot know what the refresh
// will land in. Other checks are an earlier case's. Their refresh takes no lease
// (ensureSearchTermStats, api/related_terms.go:299-315 at B d00d0711), so the stack's hold of
// search-term-stats does not keep it from writing, and a check whose record does not show whether
// one started may never get a fact: no window waits for it, a window its refresh writes in fails
// naming it (identifierDeferredTermsMark), and so does the last release of the database's hold
// (identifierDeferredWrites). A check whose reason no class names is an error naming it.
func identifierChecksOwed(checks []identifierRelatedCheck, own bool) (owed, deferred []identifierRelatedCheck, err error) {
	for _, c := range checks {
		switch identifierRelatedCheckClass(c) {
		case identifierCheckStarts:
			owed = append(owed, c)
		case identifierCheckStartsNone:
		case identifierCheckAmbiguous:
			if own {
				return nil, nil, fmt.Errorf("a related check on project %s whose record (reason %s) does not show whether it started a term-statistics refresh", c.project, c.reason)
			}
			deferred = append(deferred, c)
		default:
			return nil, nil, fmt.Errorf("a related check on project %s with reason %q, which no class of the term-statistics wait names", c.project, c.reason)
		}
	}
	return owed, deferred, nil
}

// identifierTermStatsOwed is, in order, each project without a search_term_totals row as the write
// began (not in totals, so one the write created too) whose term-statistics refresh one of checks,
// the write's own, started (identifierChecksOwed). A check there whose reason does not show whether
// it started one, or whose reason no class names, is an error naming it.
func identifierTermStatsOwed(totals map[string]bool, checks []identifierRelatedCheck) ([]string, error) {
	var unheld []identifierRelatedCheck
	for _, c := range checks {
		if !totals[c.project] {
			unheld = append(unheld, c)
		}
	}
	owed, _, err := identifierChecksOwed(unheld, true)
	if err != nil {
		return nil, err
	}
	projects := map[string]bool{}
	for _, c := range owed {
		projects[c.project] = true
	}
	return slices.Sorted(maps.Keys(projects)), nil
}

// identifierChecksSince is a check of each of projects that began at since, the start of the write
// whose own checks owe their refresh.
func identifierChecksSince(projects []string, since time.Time) []identifierRelatedCheck {
	checks := make([]identifierRelatedCheck, 0, len(projects))
	for _, project := range projects {
		checks = append(checks, identifierRelatedCheck{project: project, began: since})
	}
	return checks
}

// identifierTermStatsFailedLine is the line the term-statistics refresh logs when it fails
// (api/related_terms.go:306 at B d00d0711), after which it commits nothing.
const identifierTermStatsFailedLine = "refresh the search term statistics of a project the related-item check found without them"

// identifierTermStatsFailedSince reports whether output, lines of a process's log, holds the failure
// line of the term-statistics refresh of project (identifierTermStatsFailedLine) logged at or after
// since: a line logged before it is a refresh no check since may have started.
func identifierTermStatsFailedSince(output, project string, since time.Time) bool {
	for line := range strings.Lines(output) {
		parts := identifierProcessLogLine.FindStringSubmatch(strings.TrimRight(line, "\n"))
		if parts == nil || !strings.Contains(parts[2], identifierTermStatsFailedLine) || !strings.Contains(parts[3]+" ", " project="+project+" ") {
			continue
		}
		if at, err := time.Parse(time.RFC3339Nano, parts[1]); err == nil && !at.Before(since) {
			return true
		}
	}
	return false
}

// identifierReadTermTotals reads, as a write begins on q's database, the projects that hold a
// search_term_totals row: any other project, one the write creates among them, has its first
// related-item check start a term-statistics refresh. It answers nil where the database keeps no
// related_checks or no search_term_totals.
func identifierReadTermTotals(ctx context.Context, q r4FactReader) (map[string]bool, error) {
	var kept bool
	if err := q.QueryRow(ctx, `SELECT to_regclass('public.related_checks') IS NOT NULL AND to_regclass('public.search_term_totals') IS NOT NULL`).Scan(&kept); err != nil || !kept {
		return nil, err
	}
	var projects []string
	if err := q.QueryRow(ctx, `SELECT coalesce(array_agg(project_key), '{}') FROM search_term_totals`).Scan(&projects); err != nil {
		return nil, fmt.Errorf("read the projects with term statistics: %w", err)
	}
	totals := make(map[string]bool, len(projects))
	for _, project := range projects {
		totals[project] = true
	}
	return totals, nil
}

// identifierTermStatsWaiting reads which of owed, checks whose project's term-statistics refresh a
// wait holds for (identifierChecksOwed), are still waiting (identifierChecksWaiting over the
// projects that hold a search_term_totals row now), and answers the busy reason naming them.
func identifierTermStatsWaiting(ctx context.Context, q r4FactReader, failed string, owed []identifierRelatedCheck) (string, []identifierRelatedCheck, error) {
	projects := make([]string, 0, len(owed))
	for _, c := range owed {
		projects = append(projects, c.project)
	}
	var refreshed []string
	if err := q.QueryRow(ctx, `SELECT coalesce(array_agg(project_key), '{}') FROM search_term_totals WHERE project_key = any($1)`, projects).Scan(&refreshed); err != nil {
		return "", nil, fmt.Errorf("read the term statistics of the projects a refresh was started for: %w", err)
	}
	totals := make(map[string]bool, len(refreshed))
	for _, project := range refreshed {
		totals[project] = true
	}
	waiting := identifierChecksWaiting(totals, failed, owed)
	return fmt.Sprintf("term-statistics refreshes owed for %s, waiting for %s", identifierChecksNamed(owed), identifierChecksNamed(waiting)), waiting, nil
}

// identifierChecksWaiting is each of owed still waiting for its project's term-statistics refresh:
// one whose project is not in totals, the projects holding a search_term_totals row, which the
// refresh writes with the statistics in one transaction (api/related_terms.go:196-226 at B
// d00d0711), and whose project's failure failed, lines of the serving process's log, does not hold
// logged since the check began (identifierTermStatsFailedSince).
func identifierChecksWaiting(totals map[string]bool, failed string, owed []identifierRelatedCheck) []identifierRelatedCheck {
	var waiting []identifierRelatedCheck
	for _, c := range owed {
		if !totals[c.project] && !identifierTermStatsFailedSince(failed, c.project, c.began) {
			waiting = append(waiting, c)
		}
	}
	return waiting
}

// identifierChecksNamed names each of checks by its project, its reason where it has one, and when
// it began where that is known.
func identifierChecksNamed(checks []identifierRelatedCheck) string {
	names := make([]string, 0, len(checks))
	for _, c := range checks {
		name := c.project
		if c.reason != "" {
			name += " (reason " + c.reason + ")"
		}
		if !c.began.IsZero() {
			name += " from " + c.began.UTC().Format(time.RFC3339Nano)
		}
		names = append(names, name)
	}
	return "[" + strings.Join(names, "; ") + "]"
}

// identifierUnrefreshedChecksQuery reads each related check recorded at or after $1, of project $2
// or of every project where $2 is empty, whose project holds no search_term_totals row: its project,
// its reason, "" for none, whether it recorded terms, and when the check began. A check recorded
// before $1, the serving process's registration (identifierRoleStack.servingSince), started its
// refresh on the lifetime of an earlier process (ensureSearchTermStats,
// api/related_terms.go:299-315 at B d00d0711), whose stop lost it.
const identifierUnrefreshedChecksQuery = `SELECT project_key, coalesce(reason, ''), coalesce(cardinality(terms), 0) > 0,
	  created_at - coalesce(total_ms, 0) * interval '1 millisecond'
	FROM public.related_checks c
	WHERE c.created_at >= $1 AND ($2 = '' OR c.project_key = $2)
	  AND NOT EXISTS (SELECT FROM public.search_term_totals t WHERE t.project_key = c.project_key)`

// identifierUnrefreshedChecks reads identifierUnrefreshedChecksQuery from served, of project alone
// where it is not empty.
func identifierUnrefreshedChecks(ctx context.Context, q r4FactReader, served time.Time, project string) ([]identifierRelatedCheck, error) {
	rows, err := q.Query(ctx, identifierUnrefreshedChecksQuery, served, project)
	if err != nil {
		return nil, fmt.Errorf("read the related checks without term statistics: %w", err)
	}
	checks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (identifierRelatedCheck, error) {
		var c identifierRelatedCheck
		err := row.Scan(&c.project, &c.reason, &c.picked, &c.began)
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the related checks without term statistics: %w", err)
	}
	return checks, nil
}

// identifierAwaitTermStatsRefresh waits, within bound, until no related check the serving process
// recorded since served, of project alone where it is not empty, on a project still without term
// statistics owes a wait (identifierChecksOwed over own), each read by identifierTermStatsWaiting
// against failed, the serving processes' log, where failed is not nil. It answers each check any of
// its reads found owed, empty where it held for none; those it deferred, each check whose record
// leaves it unclear that any of its reads found, but, where the wait ended on every project's fact,
// for one of a project a check it waited for started a refresh of; and how long it held. An error
// names a check an own write's record leaves unclear at once, and once bound passes the checks still
// waiting.
func identifierAwaitTermStatsRefresh(ctx context.Context, q r4FactReader, failed func() string, served time.Time, project string, own bool, bound time.Duration) (owedSeen, deferred []identifierRelatedCheck, held time.Duration, err error) {
	began := time.Now()
	var waiting, unclearSeen []identifierRelatedCheck
	var reading string
	identifierAwait(bound, func() bool {
		var checks, owed, unclear []identifierRelatedCheck
		if checks, err = identifierUnrefreshedChecks(ctx, q, served, project); err == nil {
			owed, unclear, err = identifierChecksOwed(checks, own)
		}
		for _, c := range owed {
			if !slices.Contains(owedSeen, c) {
				owedSeen = append(owedSeen, c)
			}
		}
		for _, c := range unclear {
			if !slices.Contains(unclearSeen, c) {
				unclearSeen = append(unclearSeen, c)
			}
		}
		if err != nil || len(owed) == 0 {
			waiting = nil
			return true
		}
		var lines string
		if failed != nil {
			lines = failed()
		}
		reading, waiting, err = identifierTermStatsWaiting(ctx, q, lines, owed)
		return err != nil || len(waiting) == 0
	})
	held = time.Since(began)
	var settled []string
	if err == nil && len(waiting) == 0 {
		settled = identifierProjectsOf(owedSeen)
	}
	for _, c := range unclearSeen {
		if !slices.Contains(settled, c.project) {
			deferred = append(deferred, c)
		}
	}
	switch {
	case err != nil:
		return owedSeen, deferred, held, err
	case len(waiting) > 0:
		return owedSeen, deferred, held, fmt.Errorf("waited %s for the term-statistics refreshes of related checks to commit or fail, which each check still waiting causes: %s", bound, reading)
	}
	return owedSeen, deferred, held, nil
}

// awaitTermStats waits on s before a write, within identifierTermStatsBound, for the refresh each
// related check s's serving process recorded since it registered may have started, of project alone
// where it is not empty (identifierAwaitTermStatsRefresh), against the failure lines of every
// process serving the database (termStatsFailures): with own, the write's own seed's checks, whose
// unclear record fails the seed at once; else an earlier case's, waited out so the next window
// starts clean, but for those whose record does not show whether they started one, kept on the
// database's deferred set (identifierDeferredSet): no window waits for one, a window its refresh
// writes in fails naming it (identifierDeferredTermsMark), and so does the last release of the hold
// of search-term-stats (identifierDeferredWrites). A wait that ended on the fact of each project it
// waited for settles those projects' deferred checks (settleDeferred); a failed one settles none. A
// stack no Dispatch process serves waits for nothing: a refresh runs on the process whose check
// started it, and a check recorded before the next process registers is not read
// (identifierUnrefreshedChecksQuery). A wait that held for any check is logged on a
// "term-stats-wait:" line through logf, with s's role, caseName, label, the checks, the time it held
// and the bound, and each check first deferred on the database on a "term-stats-deferred:" line.
func (s *identifierRoleStack) awaitTermStats(caseName string, logf func(string, ...any), label, project string, own bool) error {
	if s.Process == nil && s.servingOutput == nil {
		return nil
	}
	ctx := context.Background()
	var kept bool
	if err := s.Pool.QueryRow(ctx, `SELECT to_regclass('public.related_checks') IS NOT NULL AND to_regclass('public.search_term_totals') IS NOT NULL`).Scan(&kept); err != nil || !kept {
		return err
	}
	served, err := s.servingSince()
	if err != nil {
		return fmt.Errorf("read when the serving process registered, which bounds the term-statistics refreshes owed: %w", err)
	}
	bound := identifierTermStatsBound
	owed, deferred, held, err := identifierAwaitTermStatsRefresh(ctx, s.Pool, s.termStatsFailures, served, project, own, bound)
	if len(owed) > 0 && logf != nil {
		logf("term-stats-wait: role=%s case=%s label=%q checks=%s waited=%s bound=%s", s.Role, caseName, label, identifierChecksNamed(owed), held.Round(time.Millisecond), bound)
	}
	var settleErr error
	if err == nil {
		settleErr = s.settleDeferred(identifierProjectsOf(owed))
	}
	added, deferErr := s.deferTermStats(deferred, caseName, label)
	if len(added) > 0 && logf != nil {
		logf("term-stats-deferred: role=%s case=%s label=%q checks=%s", s.Role, caseName, label, identifierChecksNamed(added))
	}
	return errors.Join(err, settleErr, deferErr)
}

// termStatsFailures is each term-statistics refresh failure line every process serving s's
// database has logged (identifierStacksOnDatabaseOf): a check s's wait reads may be another
// process's, whose refresh logs its failure there alone. A stack with no serving process adds none.
func (s *identifierRoleStack) termStatsFailures() string {
	var lines strings.Builder
	for _, each := range identifierStacksOnDatabaseOf(s) {
		if logged, err := each.servingLines(identifierTermStatsFailedLine); err == nil {
			lines.WriteString(logged)
		}
	}
	return lines.String()
}

// identifierProjectsOf is the project of each of checks.
func identifierProjectsOf(checks []identifierRelatedCheck) []string {
	projects := make([]string, 0, len(checks))
	for _, c := range checks {
		projects = append(projects, c.project)
	}
	return projects
}

// awaitEarlierTermStats is the wait for earlier cases' related checks of every project before a
// window opens on s (awaitTermStats, own false).
func (s *identifierRoleStack) awaitEarlierTermStats(caseName string, logf func(string, ...any), label string) error {
	return s.awaitTermStats(caseName, logf, label, "", false)
}

// identifierDeferredCheck is a related check deferred on a database (identifierChecksOwed): the
// check, and the case and label of the window whose wait first found it.
type identifierDeferredCheck struct {
	check           identifierRelatedCheck
	caseName, label string
}

// identifierDeferredSet is the related checks deferred on one database, which every stack serving
// it shares: head and base serve one database in mixed-build, and each one's opening wait reads
// every process's checks, so a check is kept once, a wait on either stack settles it for both, and a
// window or the last release names its write once. mu guards checks.
type identifierDeferredSet struct {
	mu     sync.Mutex
	checks []identifierDeferredCheck
}

var (
	identifierDeferredSetsMu sync.Mutex
	identifierDeferredSets   = map[string]*identifierDeferredSet{}
)

// identifierDeferredOn is the deferred set of the database at databaseURL, named as the holds name
// it (identifierSweepHoldKey).
func identifierDeferredOn(databaseURL string) (*identifierDeferredSet, error) {
	key, err := identifierSweepHoldKey(databaseURL)
	if err != nil {
		return nil, err
	}
	identifierDeferredSetsMu.Lock()
	defer identifierDeferredSetsMu.Unlock()
	set := identifierDeferredSets[key]
	if set == nil {
		set = &identifierDeferredSet{}
		identifierDeferredSets[key] = set
	}
	return set, nil
}

// add keeps each of checks d does not hold yet, found by the wait of caseName's window labelled
// label, and answers those it added.
func (d *identifierDeferredSet) add(checks []identifierRelatedCheck, caseName, label string) []identifierRelatedCheck {
	d.mu.Lock()
	defer d.mu.Unlock()
	var added []identifierRelatedCheck
	for _, c := range checks {
		if slices.ContainsFunc(d.checks, func(each identifierDeferredCheck) bool { return each.check == c }) {
			continue
		}
		d.checks = append(d.checks, identifierDeferredCheck{check: c, caseName: caseName, label: label})
		added = append(added, c)
	}
	return added
}

// settle drops from d the checks of projects, each a project whose fact was read: a wait that
// ended on its totals row or its failure, or a window that named its write, so no later read names
// that row again.
func (d *identifierDeferredSet) settle(projects []string) {
	if len(projects) == 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.checks = slices.DeleteFunc(d.checks, func(each identifierDeferredCheck) bool { return slices.Contains(projects, each.check.project) })
}

// list is the checks d holds.
func (d *identifierDeferredSet) list() []identifierDeferredCheck {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.checks)
}

// take answers the checks d holds, after which it holds none.
func (d *identifierDeferredSet) take() []identifierDeferredCheck {
	d.mu.Lock()
	defer d.mu.Unlock()
	checks := d.checks
	d.checks = nil
	return checks
}

// deferTermStats keeps each of checks on the deferred set of s's database (identifierDeferredSet.add)
// and answers those it added.
func (s *identifierRoleStack) deferTermStats(checks []identifierRelatedCheck, caseName, label string) ([]identifierRelatedCheck, error) {
	set, err := identifierDeferredOn(s.DatabaseURL)
	if err != nil {
		return nil, err
	}
	return set.add(checks, caseName, label), nil
}

// settleDeferred drops from the deferred set of s's database the checks of projects, once a wait
// has read each one's fact (identifierDeferredSet.settle).
func (s *identifierRoleStack) settleDeferred(projects []string) error {
	set, err := identifierDeferredOn(s.DatabaseURL)
	if err != nil {
		return err
	}
	set.settle(projects)
	return nil
}

// takeDeferredWrites is identifierDeferredWrites over the checks deferred on s's database, read
// through q, after which the database keeps none: the last release of the hold of
// search-term-stats reads it, and past that release the leased pass may write the projects too.
// None where none is deferred.
func (s *identifierRoleStack) takeDeferredWrites(ctx context.Context, q r4FactReader) ([]string, error) {
	set, err := identifierDeferredOn(s.DatabaseURL)
	if err != nil {
		return nil, err
	}
	deferred := set.take()
	if len(deferred) == 0 {
		return nil, nil
	}
	return identifierDeferredWrites(ctx, q, deferred)
}

// identifierDeferredTotals reads on q the search_term_totals row of each project of deferred, as
// "refreshed_at <time> xmin <id>", "" for a project that holds none. A refresh writes the row in the
// transaction that writes the project's search_term_stats (api/related_terms.go:154 and :176 at B
// d00d0711), and any write of the row moves its xmin.
func identifierDeferredTotals(ctx context.Context, q r4FactReader, deferred []identifierDeferredCheck) (map[string]string, error) {
	totals := make(map[string]string, len(deferred))
	projects := make([]string, 0, len(deferred))
	for _, d := range deferred {
		totals[d.check.project] = ""
		projects = append(projects, d.check.project)
	}
	rows, err := q.Query(ctx, `SELECT project_key, 'refreshed_at ' || refreshed_at::text || ' xmin ' || xmin::text FROM search_term_totals WHERE project_key = any($1)`, projects)
	if err != nil {
		return nil, fmt.Errorf("read the term statistics of the projects of the deferred related checks: %w", err)
	}
	for rows.Next() {
		var project, at string
		if err := rows.Scan(&project, &at); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the term statistics of the projects of the deferred related checks: %w", err)
		}
		totals[project] = at
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the term statistics of the projects of the deferred related checks: %w", err)
	}
	return totals, nil
}

// identifierDeferredWrites names, for each of deferred, a refresh of its project that wrote: the
// project holds a search_term_totals row, which it lacked as the check was deferred
// (identifierUnrefreshedChecksQuery), so a refresh wrote it since the check began, and neither a
// wait read the project's fact nor a window named the write, either of which settles the check
// (identifierDeferredSet.settle). The last release of a database's hold of search-term-stats reads
// it while the hold stands (releaseIdleDuties), so no leased pass has written.
func identifierDeferredWrites(ctx context.Context, q r4FactReader, deferred []identifierDeferredCheck) ([]string, error) {
	totals, err := identifierDeferredTotals(ctx, q, deferred)
	if err != nil {
		return nil, err
	}
	var named []string
	for _, d := range deferred {
		if at := totals[d.check.project]; at != "" {
			named = append(named, fmt.Sprintf("a term-statistics refresh of project %s wrote its totals row (%s) with no window waiting for it, after the related check %s that may have started it, deferred by case %s before its window %q",
				d.check.project, at, identifierChecksNamed([]identifierRelatedCheck{d.check}), d.caseName, d.label))
		}
	}
	return named, nil
}

// identifierDeferredTermsMark is what a window read, as it opened on a database, of the related
// checks deferred there: the window's label, the database's URL and deferred set, which a read
// again reads, and before, each deferred project's totals row as "refreshed_at <time> xmin <id>",
// "" where it held none (identifierDeferredTotals).
type identifierDeferredTermsMark struct {
	label, databaseURL string
	set                *identifierDeferredSet
	before             map[string]string
}

// identifierMarkDeferredTerms reads the mark of the window labelled label on the database at
// databaseURL, over its deferred set (identifierDeferredOn); nil where nothing is deferred there.
func identifierMarkDeferredTerms(databaseURL, label string) (*identifierDeferredTermsMark, error) {
	set, err := identifierDeferredOn(databaseURL)
	if err != nil {
		return nil, err
	}
	checks := set.list()
	if len(checks) == 0 {
		return nil, nil
	}
	before, err := identifierReadDeferredTotals(databaseURL, checks)
	if err != nil {
		return nil, err
	}
	return &identifierDeferredTermsMark{label: label, databaseURL: databaseURL, set: set, before: before}, nil
}

// identifierWriterTerms is the mark of the related checks deferred on a request's database for the
// writer window labelled label that closes after the request's capture (recordClosed), read while
// the capture still holds the sweep (read): the capture's own release names and settles a deferred
// write inside the capture, and the writer window names one in the tail after that release, which a
// mark read only as the tail begins would hold in its before. err is what kept it from being read,
// and taken whether it was.
type identifierWriterTerms struct {
	label string
	mark  *identifierDeferredTermsMark
	err   error
	taken bool
}

// read reads w's mark on the database at databaseURL (identifierMarkDeferredTerms).
func (w *identifierWriterTerms) read(databaseURL string) {
	w.mark, w.err = identifierMarkDeferredTerms(databaseURL, w.label)
	w.taken = true
}

// identifierReadDeferredTotals is identifierDeferredTotals on a connection of its own to the
// database at databaseURL, which needs no stack serving it.
func identifierReadDeferredTotals(databaseURL string, deferred []identifierDeferredCheck) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), r4WindowSettleBound)
	defer cancel()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect to read the term statistics of the deferred related checks' projects: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	return identifierDeferredTotals(ctx, conn, deferred)
}

// writes names, by the check whose project it is, each project of a check still deferred whose
// totals row changed since m was read (identifierDeferredWritesBetween), and settles those checks,
// so neither a later window nor the last release names the row again; none for a nil m.
func (m *identifierDeferredTermsMark) writes() ([]string, error) {
	if m == nil {
		return nil, nil
	}
	deferred := m.set.list()
	if len(deferred) == 0 {
		return nil, nil
	}
	after, err := identifierReadDeferredTotals(m.databaseURL, deferred)
	if err != nil {
		return nil, err
	}
	named, written := identifierDeferredWritesBetween(m.before, after, deferred, m.label)
	m.set.settle(written)
	return named, nil
}

// identifierDeferredWritesBetween names each of deferred whose project's totals row before, as the
// window labelled label opened, does not match after, as it closed, and answers those projects: a
// refresh of the project wrote in the window, which no step of the window started, since a wait
// that read the fact of a refresh of its own settles the project's deferred checks first, and the
// check's refresh, which takes no lease, is its likely writer. A check deferred after the window
// opened is not read.
func identifierDeferredWritesBetween(before, after map[string]string, deferred []identifierDeferredCheck, label string) (named, projects []string) {
	for _, d := range deferred {
		was, marked := before[d.check.project]
		if !marked || after[d.check.project] == was {
			continue
		}
		named = append(named, fmt.Sprintf("a term-statistics refresh of project %s wrote its totals row inside the window %q, which no step of the window started: the likely writer is the refresh of the related check %s, deferred by case %s before its window %q",
			d.check.project, label, identifierChecksNamed([]identifierRelatedCheck{d.check}), d.caseName, d.label))
		projects = append(projects, d.check.project)
	}
	return named, projects
}

// stepWork answers the work a write owes on s's database that only its window shows
// (identifierStepWork), and the projects it owes a refresh of: window is the write's own
// transactions, totals what identifierReadTermTotals read as it began, nil owing none, and since
// when it began. Each term-statistics refresh a related-item check the write committed started
// (identifierTermStatsOwed) is owed until identifierTermStatsWaiting reads it settled, a failure
// line counting only where it was logged since; the poll that first reads every one settled settles
// those projects' deferred checks (settleDeferred), and a wait that ends before it settles none. A
// check whose reason does not show whether it started one is an error naming it.
func (s *identifierRoleStack) stepWork(ctx context.Context, window identifierXactWindow, totals map[string]bool, since time.Time) (*identifierStepWork, []string, error) {
	work := &identifierStepWork{termStatsBound: identifierTermStatsBound}
	if totals == nil {
		return work, nil, nil
	}
	before, _, ok := window.bounds()
	if !ok {
		return nil, nil, fmt.Errorf("the write's window is unread: %+v", window)
	}
	rows, err := s.Pool.Query(ctx, `SELECT project_key, coalesce(reason, ''), coalesce(cardinality(terms), 0) > 0, xmin::text FROM related_checks WHERE xmin::text::bigint >= $1`, int64(before.xmin&0xffffffff))
	if err != nil {
		return nil, nil, fmt.Errorf("read the related checks: %w", err)
	}
	var checks []identifierRelatedCheck
	for rows.Next() {
		var c identifierRelatedCheck
		var xmin string
		if err := rows.Scan(&c.project, &c.reason, &c.picked, &xmin); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("read the related checks: %w", err)
		}
		if x, err := strconv.ParseUint(xmin, 10, 64); err == nil && window.xid32Own(x, false) {
			checks = append(checks, c)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the related checks: %w", err)
	}
	owed, err := identifierTermStatsOwed(totals, checks)
	if err != nil || len(owed) == 0 {
		return work, owed, err
	}
	work.termStats = func(ctx context.Context) (string, bool, error) {
		failed, _ := s.servingLines(identifierTermStatsFailedLine)
		reason, waiting, err := identifierTermStatsWaiting(ctx, s.Pool, failed, identifierChecksSince(owed, since))
		if err == nil && len(waiting) == 0 {
			err = s.settleDeferred(owed)
		}
		return reason, len(waiting) > 0, err
	}
	return work, owed, nil
}

// identifierCoverageFoldBound is the most the coverage fold takes to move a delta once its write
// commits: one fold period with its jitter and one fold's timeout (coverageFoldInterval,
// coverageFoldJitter, coverageFoldTimeout, embedqueue/counts.go:43-45 at B d00d0711).
const identifierCoverageFoldBound = 21 * time.Second

// identifierNodeBackfillBound is two ticks of the decisions step, since a row that lands just after
// one tick's read waits for the next, and 15 s for that tick's backfill to write and commit its
// batches: a node still owed after it is a backfill that fails, not one that is slow.
const identifierNodeBackfillBound = 2*docs.BlockIndexReconcileInterval + 15*time.Second

// identifierNodeBackfillOwed reads whether the decisions step owes a node on pool's database, and
// what it read. While processes of more than one build serve the database, each tick of the step
// writes the node of every row that no node names (docs' DecisionStep.probe, graphcensus.AsksOwed),
// such as a document a builder inserts by SQL, dated at the row's created_at, so its graph_nodes
// and graph_tuples rows commit after the write that left the row returned. Every process ticks each
// docs.BlockIndexReconcileInterval. While one build serves the database, the step stops reading
// what it owes once a read finds nothing, so nothing would write and nothing is owed. Builds are
// counted as each server counts them (identifierLiveBuildsSQL), not through this binary's
// processes.Live.
func identifierNodeBackfillOwed(ctx context.Context, pool *pgxpool.Pool) (string, bool, error) {
	var builds int
	if err := pool.QueryRow(ctx, identifierLiveBuildsSQL, identifierServerLiveWindow.Seconds()).Scan(&builds); err != nil {
		return "", false, fmt.Errorf("read the builds live: %w", err)
	}
	if builds < 2 {
		return "", false, nil
	}
	owed, err := graphcensus.AsksOwed(ctx, &store.Store{Pool: store.NewPool(pool)})
	if err != nil {
		return "", false, fmt.Errorf("read what the decisions step owes: %w", err)
	}
	if !owed {
		return "", false, nil
	}
	return fmt.Sprintf("the decisions step owes nodes, %d builds live", builds), true, nil
}

// identifierSearchIndexBusy is the settle's reading of the search index (api.RunSearchItemsWorker):
// busy while search_items_queue holds a row the worker has yet to drain into search_items.
func identifierSearchIndexBusy(queued int) (string, bool) {
	if queued == 0 {
		return "", false
	}
	return fmt.Sprintf("search_items_queue rows the search index has not drained: %d", queued), true
}

// identifierKeywordFillBusy is the settle's reading of the keyword fill (textversions.Run), as
// r4AwaitCursors reads it: on a stack where it runs (runs, its cursor row exists), busy while its
// cursor stands before newest, the newest event.
func identifierKeywordFillBusy(runs bool, position, newest int64) (string, bool) {
	if !runs || position >= newest {
		return "", false
	}
	return fmt.Sprintf("keyword fill cursor at event %d, before the newest event %d", position, newest), true
}

// identifierKeywordFillBound is how long a settle waits for the keyword fill's cursor: a hold
// whose holder stopped is taken within 25 s of its last renewal (textversions' holdOptions.TTL and
// standbyRetry), a fill paused by a slow answers read waits 10 s past it (sessionanswers.SlowWithin),
// and its next pass passes every event up to the safe horizon.
const identifierKeywordFillBound = time.Minute

// identifierLegionFactsBusy is the settle's reading of the Legion facts loop (legionfacts.Run), as
// r4AwaitCursors reads it: on a stack where it runs (runs, its events cursor row exists), busy
// while that cursor stands before newest, the newest event.
func identifierLegionFactsBusy(runs bool, position, newest int64) (string, bool) {
	if !runs || position >= newest {
		return "", false
	}
	return fmt.Sprintf("Legion facts events cursor (issue_facts_cursor) at event %d, before the newest event %d", position, newest), true
}

// identifierLegionFactsBound is how long a settle waits for the Legion facts loop's events cursor:
// a pass moves it over an event within the pass running when the event commits, one lease retry
// (PassRetry, 10 s, and up to a tenth more) and its own pass, and over an event a write held back
// within PassRetry of that write's end, inside the minute the loop allows a row to stand behind
// its event (legionfacts.Freshness; legionfacts/consumer.go:29-58 and :94 at W 6cece6d2, :30-59 and
// :104 at B d00d0711 and H).
const identifierLegionFactsBound = time.Minute

// identifierSpecVectorLeft is one build's own predicate of a spec version the keyword spec vector
// pass leaves unmarked for a later sweep (its specVectorLeftSQL): SQL over artifact_versions
// aliased av, and Forms, whether a version whose form row records a text form is a document version
// there, as identifierSpecVectorLeft.holds reads a snapshot. Build names the build in a refusal.
type identifierSpecVectorLeft struct {
	Build string
	SQL   string
	Forms bool
}

// identifierSpecVectorLeftW is W's: a version that holds markdown and no vector
// (textversions/specvectors.go:138 at W 6cece6d2).
var identifierSpecVectorLeftW = identifierSpecVectorLeft{Build: "W 6cece6d2", SQL: `av.markdown is not null and av.search is null`}

// identifierSpecVectorLeftB is B's: a document version, whole or delta, with no vector
// (specVectorLeftSQL, versions.IsDocument("av") and versions.SearchOf("av") is null,
// textversions/specvectors.go:141 at B d00d0711; versions/versions.go:256-260 and :238-241 there),
// written out, so a delta version, whose text its form row records (artifact_version_forms), and
// which holds no markdown, counts too.
var identifierSpecVectorLeftB = identifierSpecVectorLeft{Build: "B d00d0711", Forms: true,
	SQL: `(av.markdown is not null or exists (select from public.artifact_version_forms version_form where version_form.version_id = av.id and version_form.text_form is not null)) and artifact_version_search(av.search) is null`}

// identifierSpecVectorLeftH is H's, composed of H's own versions package as its
// textversions/specvectors.go:141 composes it.
var identifierSpecVectorLeftH = identifierSpecVectorLeft{Build: "H", Forms: true,
	SQL: dispatchversions.IsDocument("av") + ` and ` + dispatchversions.SearchOf("av") + ` is null`}

// identifierSpecVectorBuilds are the commits whose own spec vector left predicate the harness
// cites: W, the warning release, and B, main at d00d0711.
var identifierSpecVectorBuilds = map[string]identifierSpecVectorLeft{
	"6cece6d2631cdcae657df24b08c873a9acc6e08d": identifierSpecVectorLeftW,
	"d00d0711341df8d9c0551ca3261a506646c8ac75": identifierSpecVectorLeftB,
}

// identifierStoreTestBuild is the build a test stack on a storetest database names, whose schema is
// the head's: B at d00d0711, whose spec vector left predicate is the head's
// (TestIdentifierSpecVectorOwedCountIsEachBuildsOwn).
const identifierStoreTestBuild = "d00d0711341df8d9c0551ca3261a506646c8ac75"

// identifierSpecVectorLeftOf is the spec vector left predicate of the build input runs: W's or B's
// by its commit (identifierSpecVectorBuilds), or H's for the head under test (idRefDispatchCommitEnv).
// A build of any other commit has no cited predicate and is refused naming it.
func identifierSpecVectorLeftOf(input identifierRoleInput) (identifierSpecVectorLeft, error) {
	if left, ok := identifierSpecVectorBuilds[input.DispatchCommit]; ok {
		return left, nil
	}
	if head := strings.TrimSpace(os.Getenv(idRefDispatchCommitEnv)); input.DispatchCommit != "" && input.DispatchCommit == head {
		return identifierSpecVectorLeftH, nil
	}
	return identifierSpecVectorLeft{}, fmt.Errorf("role %s runs build %q, for which the harness cites no keyword spec vector left predicate (W 6cece6d2, B d00d0711, or the head %s)",
		input.Role, input.DispatchCommit, idRefDispatchCommitEnv)
}

// identifierSpecVectorOwedSQL is whether the keyword spec vector pass of the build whose left
// predicate is left has yet to mark the keyword table's row k: an issue row with no mark in
// search_text_versions_spec and a later row of the same issue, the pass's own candidates
// (textversions/specvectors.go sweepCandidatesSQL), less a row whose spec version the build's pass
// leaves unmarked for a later sweep (specVectorLeftSQL in sweepKeysQuery). Those statements are at
// :158-174, :138 and :202-209 at W 6cece6d2, and at :161-177, :141 and :205-212 at B d00d0711 and
// H; only the left predicate differs. The keyword fill's holder runs the pass after each fill pass
// that caught up (textversions/run.go:161-168 and :368 at W, :179-182 and :399 at B and H), so the
// fill's cursor at the newest event says nothing of the marks, and every row the condition holds
// is one the pass marks next. Each term is an EXISTS or a comparison of columns no row holds null,
// so it is never null.
func identifierSpecVectorOwedSQL(left identifierSpecVectorLeft) string {
	return `k.kind = 'issue'
	  AND NOT EXISTS (SELECT FROM search_text_versions_spec s WHERE s.id = k.id AND s.event_seq = k.event_seq)
	  AND EXISTS (SELECT FROM search_text_versions l WHERE l.kind = 'issue' AND l.id = k.id AND l.event_seq > k.event_seq)
	  AND NOT EXISTS (SELECT FROM artifact_versions av
		WHERE av.artifact_id = k.spec_artifact_id AND av.number = k.spec_version AND ` + left.SQL + `)`
}

// identifierSpecVectorsOwedQuery counts the replaced issue versions the keyword spec vector pass of
// left's build has yet to mark (identifierSpecVectorOwedSQL).
func identifierSpecVectorsOwedQuery(left identifierSpecVectorLeft) string {
	return `SELECT count(*) FROM search_text_versions k WHERE ` + identifierSpecVectorOwedSQL(left)
}

// TestIdentifierSpecVectorOwedCountIsEachBuildsOwn holds the keyword spec vector owed count to the
// left predicate of the build a stack runs (identifierSpecVectorLeftOf), on tables of B's and H's
// shape: a replaced, unmarked issue version whose spec version is a delta version (no markdown, its
// text form in artifact_version_forms) with no vector is left for a later sweep, so B's and H's
// count leaves it out and counts the owed issue alone, as the R4 image check does; W's predicate,
// which knows no form row, reads it owed. W's commit chooses W's predicate, B's commit B's, the
// head's commit H's, and any other commit is refused naming it. B's written-out predicate is the
// one the head's versions package composes, as textversions/specvectors.go:141 does at B d00d0711
// and H. (W's database is read with W's predicate in
// TestR4SettleSpecVectorSQLAndImageCheckGiveEachIssueOneVerdict.)
func TestIdentifierSpecVectorOwedCountIsEachBuildsOwn(t *testing.T) {
	const head = "0123456789abcdef0123456789abcdef01234567"
	t.Setenv(idRefDispatchCommitEnv, head)
	for _, c := range []struct {
		commit string
		want   identifierSpecVectorLeft
	}{
		{"6cece6d2631cdcae657df24b08c873a9acc6e08d", identifierSpecVectorLeftW},
		{"d00d0711341df8d9c0551ca3261a506646c8ac75", identifierSpecVectorLeftB},
		{head, identifierSpecVectorLeftH},
	} {
		if got, err := identifierSpecVectorLeftOf(identifierRoleInput{Role: "R", DispatchCommit: c.commit}); err != nil || got != c.want {
			t.Fatalf("build %s must read %s's predicate: %+v, %v", c.commit, c.want.Build, got, err)
		}
	}
	for _, commit := range []string{"222d669e29aab70d1db101aacab7ceabe60deaa2", ""} {
		_, err := identifierSpecVectorLeftOf(identifierRoleInput{Role: "R", DispatchCommit: commit})
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("role R runs build %q", commit)) {
			t.Fatalf("build %q must be refused naming it: %v", commit, err)
		}
		t.Logf("must-fail control build %q: %v", commit, err)
	}
	if identifierSpecVectorLeftB.SQL != identifierSpecVectorLeftH.SQL {
		t.Fatalf("B's written-out predicate must be the one the head's versions package composes:\nB %s\nH %s", identifierSpecVectorLeftB.SQL, identifierSpecVectorLeftH.SQL)
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the count's database: %v", err)
	}
	t.Cleanup(pool.Close)
	const owedSpec, deltaSpec = "0195d1a0-3242-7000-8000-0000000000c1", "0195d1a0-3242-7000-8000-0000000000c2"
	for _, statement := range []string{
		`create table search_text_versions (kind text not null, id text not null, event_seq integer not null,
			spec_artifact_id uuid, spec_version integer, primary key (kind, id, event_seq))`,
		`create table search_text_versions_spec (id text not null, event_seq integer not null, spec_vector text not null,
			primary key (id, event_seq))`,
		`create table artifact_versions (id uuid primary key default gen_random_uuid(), artifact_id uuid not null, number integer not null,
			markdown text, search tsvector, unique (artifact_id, number))`,
		`create table artifact_version_forms (version_id uuid primary key references artifact_versions (id), text_form smallint)`,
		`create function artifact_version_search(p_search tsvector) returns tsvector language sql immutable parallel safe as $$ select $1 $$`,
		`insert into artifact_versions (artifact_id, number, markdown, search) values
			('` + owedSpec + `', 1, '# alpha', 'alpha'), ('` + owedSpec + `', 2, '# beta', 'beta'),
			('` + deltaSpec + `', 1, null, null), ('` + deltaSpec + `', 2, '# delta', 'delta')`,
		`insert into artifact_version_forms select id, 2 from artifact_versions where artifact_id = '` + deltaSpec + `' and number = 1`,
		`insert into search_text_versions values
			('issue', 'SPO-1', 1, '` + owedSpec + `', 1), ('issue', 'SPO-1', 2, '` + owedSpec + `', 2),
			('issue', 'SPD-1', 1, '` + deltaSpec + `', 1), ('issue', 'SPD-1', 2, '` + deltaSpec + `', 2)`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	count := func(left identifierSpecVectorLeft) int {
		var owed int
		if err := pool.QueryRow(ctx, identifierSpecVectorsOwedQuery(left)).Scan(&owed); err != nil {
			t.Fatalf("count with %s's predicate: %v", left.Build, err)
		}
		return owed
	}
	for _, left := range []identifierSpecVectorLeft{identifierSpecVectorLeftB, identifierSpecVectorLeftH} {
		if got := count(left); got != 1 {
			t.Fatalf("%s's count must leave the delta version for a later sweep and count the owed issue alone: %d", left.Build, got)
		}
	}
	if got := count(identifierSpecVectorLeftW); got != 2 {
		t.Fatalf("W's predicate on B's tables must read the delta version owed, or this controls nothing: %d", got)
	}
	t.Logf("must-fail control W's predicate on B's tables counts %d owed, B's 1", count(identifierSpecVectorLeftW))

	snap, err := captureSchemaRows(ctx, pool)
	if err != nil {
		t.Fatalf("snapshot the count's tables: %v", err)
	}
	newest := func(issue string) map[string]any {
		return map[string]any{"kind": "issue", "id": issue, "event_seq": json.Number("2")}
	}
	for _, c := range []struct {
		issue string
		left  identifierSpecVectorLeft
		owes  bool
	}{
		{"SPO-1", identifierSpecVectorLeftB, true},
		{"SPD-1", identifierSpecVectorLeftB, false},
		{"SPD-1", identifierSpecVectorLeftH, false},
		{"SPD-1", identifierSpecVectorLeftW, true},
	} {
		if got := r4SpecVectorOwes(newest(c.issue), snap, c.left); got != c.owes {
			t.Fatalf("the image check with %s's predicate must read %s owed=%t: %t", c.left.Build, c.issue, c.owes, got)
		}
	}
}

// identifierSpecVectorsBusy is the settle's reading of the keyword spec vector pass: busy while
// owed (identifierSpecVectorsOwedQuery) replaced issue versions lack their mark.
func identifierSpecVectorsBusy(owed int) (string, bool) {
	if owed == 0 {
		return "", false
	}
	return fmt.Sprintf("replaced issue versions the keyword spec vector pass has not marked in search_text_versions_spec: %d", owed), true
}

// identifierSpecVectorBound is how long a settle waits for the keyword spec vector pass: it runs
// once the fill's pass caught up, pausing before each batch while answers reads are slow
// (sessionanswers.SlowWithin, 10 s), and a hold's first sweep rests after each batch as long as the
// batch ran. A pass that writes nothing while a process of an earlier build serves, or whose batch
// failed and waits for the fill's next pass, is named past it.
const identifierSpecVectorBound = time.Minute

// identifierAwaitSpecVectors reads owed every poll until the keyword spec vector pass has marked
// each replaced issue version (identifierSpecVectorsBusy), and fails naming the pass and what it
// still owes once bound has passed. A mark the pass writes after a window closes lands inside a
// later window, so the settle that closes a window waits for the marks of the versions its request
// replaced, and the settle that readies one for those an earlier write left. It answers how long
// it waited, zero where the pass owed nothing.
func identifierAwaitSpecVectors(ctx context.Context, owed func(context.Context) (int, error), bound, poll time.Duration) (time.Duration, error) {
	start := time.Now()
	var waited time.Duration
	for {
		count, err := owed(ctx)
		if err != nil {
			return waited, fmt.Errorf("read the marks the keyword spec vector pass owes: %w", err)
		}
		reason, busy := identifierSpecVectorsBusy(count)
		if !busy {
			return waited, nil
		}
		if waited >= bound {
			return waited, fmt.Errorf("the keyword spec vector pass (textversions' specVectors) did not settle within %s: %s", bound, reason)
		}
		select {
		case <-ctx.Done():
			return waited, fmt.Errorf("the keyword spec vector pass: %w", ctx.Err())
		case <-time.After(poll):
		}
		waited = time.Since(start)
	}
}

// identifierCheckStatesOwedBusy is the settle's reading of the check states settler
// (api.runCheckStates, which every B and H process runs; W has no such table): on a database that
// has check_states_owed (present), busy while due marks (due_at <= now()) stand. A write to a
// watched table inserts its mark in the writer's own transaction (check_states_owe, migration
// 20261206090012), whose notification wakes the settler: it deletes the mark in the transaction
// that publishes its issue's states, in its next pass, which starts a second after the pass before
// it at the soonest, or after the process's next LISTEN where the notification came while it was
// not listening (api/check_states.go:31-35, :44-47, :118-140 and :1037 at B d00d0711 and H), so a
// window closed before that pass holds the mark, a table outside every compared set. A mark due
// later, which a settle leaves to read a CI record again, is no settle's to wait for.
func identifierCheckStatesOwedBusy(present bool, due int) (string, bool) {
	if !present || due == 0 {
		return "", false
	}
	return fmt.Sprintf("check_states_owed marks due that the check states settler has not settled: %d", due), true
}

// identifierTermStatsRefreshBusy is the settle's reading of the term statistics refresh
// (api.refreshSearchTermStats), which a related-item check starts for a project with no totals row
// and which no row marks: busy while active, the database's statements naming search_term_totals
// or search_term_stats, is above zero.
func identifierTermStatsRefreshBusy(active int) (string, bool) {
	if active == 0 {
		return "", false
	}
	return fmt.Sprintf("term statistics refresh active queries: %d", active), true
}

// identifierDisplayTreeStoreBusy is the settle's reading of the display tree store a committed
// write hands to a goroutine of its own where api's storeTreesDetached exists, which runs after
// the answer and which no row marks: busy while active, the database's statements naming
// text_trees, is above zero.
func identifierDisplayTreeStoreBusy(active int) (string, bool) {
	if active == 0 {
		return "", false
	}
	return fmt.Sprintf("display tree store active queries: %d", active), true
}

// TestIdentifierQuiesceWaitsForEachWorkerARequestStarts holds the settle to the workers whose
// tables a case compares and to the two cursor workers the table guard holds to every event a
// window wrote: a queued search index row, a keyword fill cursor or a Legion facts events cursor
// before the newest event, a running term statistics query, a running display tree store, a check
// state mark due and a replaced issue version the keyword spec vector pass has not marked are each
// busy, and an empty queue, a cursor at or past the newest event, a stack with no fill cursor or no
// facts events cursor, no running query, no mark due, a database with no check_states_owed (W's)
// and every replaced version marked are not. The marks due and the unmarked versions are named by
// their tables with their count, and a facts cursor behind by its table and both event ids.
func TestIdentifierQuiesceWaitsForEachWorkerARequestStarts(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		busy func() (string, bool)
		want bool
	}{
		{"a queued search index row", func() (string, bool) { return identifierSearchIndexBusy(1) }, true},
		{"an empty search index queue", func() (string, bool) { return identifierSearchIndexBusy(0) }, false},
		{"a fill cursor before the newest event", func() (string, bool) { return identifierKeywordFillBusy(true, 41, 42) }, true},
		{"a fill cursor at the newest event", func() (string, bool) { return identifierKeywordFillBusy(true, 42, 42) }, false},
		{"a fill cursor past the newest event", func() (string, bool) { return identifierKeywordFillBusy(true, 43, 42) }, false},
		{"a stack with no fill cursor", func() (string, bool) { return identifierKeywordFillBusy(false, 0, 42) }, false},
		{"a facts events cursor before the newest event", func() (string, bool) { return identifierLegionFactsBusy(true, 41, 42) }, true},
		{"a facts events cursor at the newest event", func() (string, bool) { return identifierLegionFactsBusy(true, 42, 42) }, false},
		{"a facts events cursor past the newest event", func() (string, bool) { return identifierLegionFactsBusy(true, 43, 42) }, false},
		{"a stack with no facts events cursor", func() (string, bool) { return identifierLegionFactsBusy(false, 0, 42) }, false},
		{"a running term statistics query", func() (string, bool) { return identifierTermStatsRefreshBusy(1) }, true},
		{"no running term statistics query", func() (string, bool) { return identifierTermStatsRefreshBusy(0) }, false},
		{"a running display tree store", func() (string, bool) { return identifierDisplayTreeStoreBusy(1) }, true},
		{"no running display tree store", func() (string, bool) { return identifierDisplayTreeStoreBusy(0) }, false},
		{"check state marks due", func() (string, bool) { return identifierCheckStatesOwedBusy(true, 2) }, true},
		{"no check state mark due", func() (string, bool) { return identifierCheckStatesOwedBusy(true, 0) }, false},
		{"a database with no check_states_owed", func() (string, bool) { return identifierCheckStatesOwedBusy(false, 1) }, false},
		{"a replaced issue version the spec vector pass has not marked", func() (string, bool) { return identifierSpecVectorsBusy(1) }, true},
		{"every replaced issue version marked", func() (string, bool) { return identifierSpecVectorsBusy(0) }, false},
	} {
		if reason, busy := c.busy(); busy != c.want || (reason != "") != c.want {
			t.Errorf("%s: busy=%t reason=%q, want busy=%t with a reason exactly when busy", c.name, busy, reason, c.want)
		}
	}
	if reason, _ := identifierCheckStatesOwedBusy(true, 2); !strings.Contains(reason, "check_states_owed") || !strings.Contains(reason, ": 2") {
		t.Errorf("two check state marks due are named %q, not by their table and count", reason)
	}
	if reason, _ := identifierSpecVectorsBusy(3); !strings.Contains(reason, "search_text_versions_spec") || !strings.Contains(reason, ": 3") {
		t.Errorf("three unmarked replaced issue versions are named %q, not by their table and count", reason)
	}
	if reason, _ := identifierLegionFactsBusy(true, 41, 42); !strings.Contains(reason, "issue_facts_cursor") || !strings.Contains(reason, "event 41") || !strings.Contains(reason, "event 42") {
		t.Errorf("a facts events cursor behind the newest event is named %q, not by its table and both event ids", reason)
	}
}

// TestIdentifierClosingSettleWaitsForTheSpecVectorPass holds a window's settle to the keyword spec
// vector pass (identifierAwaitSpecVectors) on a stand-in for a database whose pass marks the issue
// version a request replaced some moments after the window's other workers have settled. A settle
// that does not wait for the pass closes the request's window before the mark lands, and the next
// case's window, whose compared set does not hold search_text_versions_spec, finds that table
// changed (identifierUnlistedTableChanges). A settle that waits closes the request's window with
// the mark in it, and the next window finds nothing. A mark that does not land within the bound
// fails the settle naming the pass.
func TestIdentifierClosingSettleWaitsForTheSpecVectorPass(t *testing.T) {
	t.Parallel()
	const markTable = "search_text_versions_spec"
	// pass is the stand-in's state: the replaced versions without a mark, the marks the table
	// holds, and how many moments pass before the pass writes the mark it owes.
	type pass struct{ owed, marks, lag int }
	moment := func(p *pass) {
		switch {
		case p.owed == 0:
		case p.lag > 0:
			p.lag--
		default:
			p.owed, p.marks = 0, p.marks+1
		}
	}
	snapshot := func(p *pass, compared bool) identifierEffectSnapshot {
		snap := identifierEffectSnapshot{Tables: map[string]string{}, Unlisted: map[string]identifierTableFingerprint{}}
		if compared {
			snap.Tables[markTable] = fmt.Sprint(p.marks)
		} else {
			snap.Unlisted[markTable] = identifierTableFingerprint{Rows: int64(p.marks), Versions: fmt.Sprint(p.marks)}
		}
		return snap
	}
	// run sends a request that replaces an issue version, whose mark lands lag moments later, then
	// the next case's request, each read of the pass taking a moment; wait is whether each window's
	// settle waits for the pass. It answers the request's window's closing snapshot, what the table
	// guard finds in the next window, and the error of a settle that failed.
	run := func(lag int, bound time.Duration, wait bool) (identifierEffectSnapshot, []identifierTableChange, error) {
		p := &pass{}
		settle := func() error {
			if !wait {
				return nil
			}
			_, err := identifierAwaitSpecVectors(context.Background(), func(context.Context) (int, error) {
				moment(p)
				return p.owed, nil
			}, bound, time.Millisecond)
			return err
		}
		p.owed, p.lag = 1, lag
		if err := settle(); err != nil {
			return identifierEffectSnapshot{}, nil, err
		}
		closed := snapshot(p, true)
		if err := settle(); err != nil {
			return closed, nil, err
		}
		before := snapshot(p, false)
		for range lag + 1 {
			moment(p)
		}
		return closed, identifierUnlistedTableChanges(before, snapshot(p, false)), nil
	}

	closed, changes, err := run(3, time.Minute, false)
	if err != nil {
		t.Fatalf("a settle that does not wait reads no pass, got %v", err)
	}
	if closed.Tables[markTable] != "0" || len(changes) != 1 || changes[0].Table != markTable {
		t.Errorf("without the wait the request's window must close before its mark lands (it closed holding %s) and the next window must find %s changed, got %v",
			closed.Tables[markTable], markTable, changes)
	}

	closed, changes, err = run(3, time.Minute, true)
	if err != nil {
		t.Fatalf("a mark that lands within the bound must pass the settle, got %v", err)
	}
	if closed.Tables[markTable] != "1" || len(changes) != 0 {
		t.Errorf("with the wait the request's window must close holding its mark (it closed holding %s) and the next window must find nothing, got %v",
			closed.Tables[markTable], changes)
	}

	if _, _, err := run(1<<30, 20*time.Millisecond, true); err == nil || !strings.Contains(err.Error(), "keyword spec vector pass") {
		t.Errorf("a mark that does not land within the bound must fail the settle naming the keyword spec vector pass, got %v", err)
	}
}

// TestIdentifierClosingSettleWaitsOutNoListenerReady holds a settle's listener_ready lead to its
// place (identifierSettleReadyLead, identifierListenerReadyOwed): the settle that closes a window,
// run while the window's opening snapshot is read and its closing one is not, does not wait for a
// report due in 10 s, and the same settle readying the window does. The readying settle also waits
// for a report due at the window's bound plus identifierReadyLeadMargin, or at a longer bound's,
// and not for one due a second later or from a listener that logged none. No settle waits for a
// report already logged inside the window, which still fails it (identifierListenerReadyInWindow).
func TestIdentifierClosingSettleWaitsOutNoListenerReady(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	lastFor := func(dueIn time.Duration) time.Time { return now.Add(dueIn - idRefListenerReadyInterval) }
	var window identifierWindowState
	window.ready("W-reply before reply-comment-v2/successor/trailing", now, identifierWindowSpanBound, nil)
	opening := identifierSettleReadyLead(window.open(), identifierWindowSpanBound)
	if _, _, err := window.snapshot(now, true); err != nil {
		t.Fatal(err)
	}
	closing := identifierSettleReadyLead(window.open(), identifierWindowSpanBound)
	if closing != 0 {
		t.Fatalf("the settle inside an open window has the lead %s, want none", closing)
	}
	if _, owed := identifierListenerReadyOwed(lastFor(10*time.Second), now, closing); owed {
		t.Error("the settle that closes a window waits for a listener_ready report due in 10s")
	}
	if until, owed := identifierListenerReadyOwed(lastFor(10*time.Second), now, opening); !owed || until != 10*time.Second {
		t.Errorf("the settle that readies a window does not wait for a listener_ready report due in 10s: owed=%t until=%s", owed, until)
	}
	edge := identifierWindowSpanBound + identifierReadyLeadMargin
	if _, owed := identifierListenerReadyOwed(lastFor(edge), now, opening); !owed {
		t.Errorf("the settle that readies a window does not wait for a report due at its bound plus the margin, %s", edge)
	}
	if _, owed := identifierListenerReadyOwed(lastFor(edge+time.Second), now, opening); owed {
		t.Errorf("the settle that readies a window waits for a report due past its bound plus the margin, %s", edge+time.Second)
	}
	longer := identifierSettleReadyLead(false, 2*time.Minute)
	if _, owed := identifierListenerReadyOwed(lastFor(2*time.Minute+identifierReadyLeadMargin), now, longer); !owed {
		t.Error("the settle that readies a window of a longer bound does not wait for a report due within that bound plus the margin")
	}
	if _, owed := identifierListenerReadyOwed(time.Time{}, now, opening); owed {
		t.Error("a listener that logged no listener_ready report owes the settle one")
	}
	inside := now.Add(-time.Second)
	for name, lead := range map[string]time.Duration{"closing": closing, "opening": opening} {
		if _, owed := identifierListenerReadyOwed(inside, now, lead); owed {
			t.Errorf("the %s settle waits for a report logged inside the window", name)
		}
	}
	if err := identifierListenerReadyInWindow("W-reply", 3, 4); err == nil || !strings.Contains(err.Error(), "W-reply listener logged 1 listener_ready reports inside the window") {
		t.Errorf("a report logged inside the window does not fail it by name: %v", err)
	}
	if err := identifierListenerReadyInWindow("W-reply", 3, 3); err != nil {
		t.Errorf("a window no report landed in fails: %v", err)
	}
}

// TestIdentifierSettleUnderAWindowsHoldWaitsOutNoListenerReady holds a settle's lead to a window's
// hold of the suggestion outcome sweep (settleReadyLead). The opener's own settle, run before it
// takes the hold, waits out a listener_ready report due at the window's bound plus
// identifierReadyLeadMargin. A settle run once the hold is taken, while the window is readied and
// its opening snapshot not yet read, waits out none, nor does one inside the open window. Once the
// closing snapshot's hold is released, the next settle has the whole lead again. A report that
// lands inside a window still fails it by name (identifierListenerReadyInWindow).
func TestIdentifierSettleUnderAWindowsHoldWaitsOutNoListenerReady(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 16, 6, 30, 0, 0, time.UTC)
	lastFor := func(dueIn time.Duration) time.Time { return now.Add(dueIn - idRefListenerReadyInterval) }
	bound := identifierWindowSpanBound
	edge := bound + identifierReadyLeadMargin
	const label = "H before client/lost-warning-build-answer"
	s := &identifierRoleStack{Role: "H", DatabaseURL: "postgres://127.0.0.1:5432/settle_under_a_windows_hold"}
	key, err := identifierSweepHoldKey(s.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	var openerLead time.Duration
	readiness := identifierWindowReadiness{
		settle: func(string) error {
			openerLead = s.settleReadyLead(bound)
			return nil
		},
		hold: func(label string) (*identifierSweepHold, error) {
			return identifierSweepHolds.take(key, label, func() (identifierSweepLock, error) {
				return &identifierFakeSweepLock{marks: []identifierSweepMark{{}}}, nil
			})
		},
		owed:    func() (identifierOwed, error) { return identifierOwed{}, nil },
		logOwed: func(string, identifierOwed, error) {},
		now:     func() time.Time { return now },
	}
	hold, readyAt, err := readiness.ready(label)
	if err != nil || hold == nil {
		t.Fatalf("readying the window answered hold=%v err=%v, want the hold taken", hold, err)
	}
	t.Cleanup(func() { _ = identifierSweepHolds.release(hold) })
	s.heldWindows(label, readyAt, bound, hold)

	if openerLead != edge {
		t.Errorf("the opener's settle, run before it took the hold, has the lead %s, want the window's bound plus the margin, %s", openerLead, edge)
	}
	if _, owed := identifierListenerReadyOwed(lastFor(edge), now, openerLead); !owed {
		t.Errorf("the opener's settle does not wait for a report due at the window's bound plus the margin, %s", edge)
	}
	if s.windowOpenOnDatabase() {
		t.Fatal("a window readied whose opening snapshot is not read reads as open")
	}
	held := s.settleReadyLead(bound)
	if held != 0 {
		t.Errorf("a settle while the window's hold is taken, before its opening snapshot, has the lead %s, want none", held)
	}
	if _, owed := identifierListenerReadyOwed(lastFor(10*time.Second), now, held); owed {
		t.Error("a settle while the window's hold is taken waits for a listener_ready report due in 10s")
	}
	if _, _, err := s.window.snapshot(now, identifierSweepHeld(s.DatabaseURL)); err != nil {
		t.Fatal(err)
	}
	if lead := s.settleReadyLead(bound); lead != 0 {
		t.Errorf("a settle inside the open window has the lead %s, want none", lead)
	}
	_, closed, err := s.window.snapshot(now.Add(time.Second), true)
	if err != nil || closed != hold {
		t.Fatalf("the closing snapshot answered hold=%v err=%v, want the opener's hold", closed, err)
	}
	if err := identifierSweepHolds.release(closed); err != nil {
		t.Fatal(err)
	}
	after := s.settleReadyLead(bound)
	if after != edge {
		t.Errorf("a settle after the window's hold was released has the lead %s, want %s", after, edge)
	}
	if _, owed := identifierListenerReadyOwed(lastFor(10*time.Second), now, after); !owed {
		t.Error("a settle after the window's hold was released does not wait for a listener_ready report due in 10s")
	}
	if err := identifierListenerReadyInWindow("H", 3, 4); err == nil || !strings.Contains(err.Error(), "H listener logged 1 listener_ready reports inside the window") {
		t.Errorf("a report logged inside the window does not fail it by name: %v", err)
	}
}

// TestIdentifierHookStackSettleWaitsOutItsListenersReport holds the settle that readies a window on
// a hook stack, whose Dispatch runs without NATS while its listener publishes on the stack's
// stream, to the listener_ready report that listener owes (listenerReadyDue): one logged 4 min 56 s
// before the settle is due in 4 s, within the lead of a window of the default bound, as on any
// stack. A stack that runs no listener owes none.
func TestIdentifierHookStackSettleWaitsOutItsListenersReport(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 16, 12, 49, 17, 0, time.UTC)
	last := now.Add(-(4*time.Minute + 56*time.Second))
	output := &cmdtest.LockedBuffer{}
	if _, err := fmt.Fprintf(output, "{\"time\":%q,\"level\":\"INFO\",\"msg\":\"legion wake report published\",\"kind\":\"listener_ready\"}\n", last.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	hook := &identifierRoleStack{Role: "W-hook", natsDisabled: true, Listener: &nativeListenerProcess{Process: &cmdtest.Process{Output: output}}}
	lead := identifierSettleReadyLead(false, identifierWindowSpanBound)
	until, readyAt, count, owed := hook.listenerReadyDue(now, lead)
	if !owed || until != 4*time.Second || !readyAt.Equal(last) || count != 1 {
		t.Fatalf("a hook stack's settle reads owed=%t until=%s from %s (count=%d), want its listener's report due in 4s from %s", owed, until, readyAt, count, last)
	}
	if _, _, _, owed := (&identifierRoleStack{Role: "W-hook", natsDisabled: true}).listenerReadyDue(now, lead); owed {
		t.Error("a stack that runs no listener owes the settle a listener_ready report")
	}
}

// identifierFakeSweepLock is a lock of the suggestion outcome sweep a test takes without a
// database: it answers its marks in turn, the last again once they run out, answers lost instead
// for every mark after the first where lost is set, and counts its releases.
type identifierFakeSweepLock struct {
	marks    []identifierSweepMark
	lost     error
	marked   int
	released int
}

func (l *identifierFakeSweepLock) mark() (identifierSweepMark, error) {
	l.marked++
	if l.lost != nil && l.marked > 1 {
		return identifierSweepMark{}, l.lost
	}
	m := l.marks[0]
	if len(l.marks) > 1 {
		l.marks = l.marks[1:]
	}
	return m, nil
}

func (l *identifierFakeSweepLock) release() error {
	l.released++
	return nil
}

// TestIdentifierWindowsOpenUnderTheSweepHold holds each window, a probe's, a request capture's and
// an R4 window, to the hold of the suggestion outcome sweep. The snapshot that opens a window an
// opener readied fails naming the window where no hold is taken on its database, and a snapshot no
// opener readied fails. A window its test abandons releases the hold its opener took, and a hold
// whose window never closed is released as its test ends, once. A window opened inside another
// window's hold takes no second hold, and its close leaves the outer hold taken. The sweep writing
// the cursor or judging a suggestion inside a held window fails it naming the table, while a
// request's insert of a suggestion and a delete's cascade do not. Readying a window settles, takes
// the hold, reads the clock and then what the sweep has yet to do, which it logs and never fails
// on; a window's span past its bound is answered for the log and fails nothing. A hold whose
// connection or transaction was lost before its window closed fails the window naming it, and is
// still released. A hold names its database by server and name alone.
func TestIdentifierWindowsOpenUnderTheSweepHold(t *testing.T) {
	t.Parallel()
	began := time.Date(2026, 12, 15, 20, 0, 0, 0, time.UTC)
	cursor := func(event int64) *int64 { return &event }
	mark := func(event int64, suggestions map[string]identifierSuggestionJudgment) identifierSweepMark {
		return identifierSweepMark{present: true, cursor: cursor(event), suggestions: suggestions}
	}
	unjudged := identifierSuggestionJudgment{outcome: "ignored"}
	opener := func(lock *identifierFakeSweepLock, opened *int) func() (identifierSweepLock, error) {
		return func() (identifierSweepLock, error) {
			*opened++
			return lock, nil
		}
	}
	t.Run("a-window-opened-without-the-hold-fails", func(t *testing.T) {
		var w identifierWindowState
		w.ready("H-reply before probe", began, identifierWindowSpanBound, nil)
		if _, _, err := w.snapshot(began, false); err == nil || !strings.Contains(err.Error(), `"H-reply before probe"`) || !strings.Contains(err.Error(), "without the hold") {
			t.Errorf("a window opened with no hold taken did not fail naming it: %v", err)
		}
		if w.open() {
			t.Error("a window refused for want of the hold is open")
		}
		if _, _, err := w.snapshot(began, true); err != nil || !w.open() {
			t.Errorf("a window opened under the hold did not open: open=%t err=%v", w.open(), err)
		}
		if _, _, err := w.snapshot(began.Add(time.Second), true); err != nil || w.open() {
			t.Errorf("the closing snapshot did not close the window: open=%t err=%v", w.open(), err)
		}
		if _, _, err := w.snapshot(began.Add(2*time.Second), true); err == nil || !strings.Contains(err.Error(), `"H-reply before probe"`) {
			t.Errorf("a snapshot after the window closed, with no opener, did not fail naming the closed window: %v", err)
		}
		var unreadied identifierWindowState
		if _, _, err := unreadied.snapshot(began, true); err == nil || !strings.Contains(err.Error(), "no opener readied") {
			t.Errorf("a snapshot no opener readied did not fail: %v", err)
		}
		if err := identifierHeldWindowRefusal("B main-control r01/lone-cr", false); err == nil || !strings.Contains(err.Error(), `"B main-control r01/lone-cr"`) {
			t.Errorf("an R4 window or a capture opened without the hold did not fail naming it: %v", err)
		}
		if err := identifierHeldWindowRefusal("B main-control r01/lone-cr", true); err != nil {
			t.Errorf("a window opened under the hold failed: %v", err)
		}
	})
	t.Run("the-hold-is-released-when-its-window-is-abandoned", func(t *testing.T) {
		const key, label = "127.0.0.1:5432/abandoned", "H-reply before probe"
		holds := &identifierSweepHoldRegistry{byKey: map[string]*identifierSweepHold{}}
		lock := &identifierFakeSweepLock{marks: []identifierSweepMark{mark(41, nil)}}
		var opened int
		c := &identifierFakeRelayCase{name: t.Name()}
		hold, err := holds.takeFor(c, key, label, opener(lock, &opened))
		if err != nil || hold == nil {
			t.Fatalf("taking the hold answered hold=%v err=%v", hold, err)
		}
		var w identifierWindowState
		w.ready(label, began, identifierWindowSpanBound, hold)
		if _, _, err := w.snapshot(began, holds.held(key)); err != nil {
			t.Fatal(err)
		}
		if newer := w.abandon(began.Add(time.Second)); newer != nil || !w.open() {
			t.Errorf("abandoning a window another opener readied since answered %v and left open=%t, want nothing and the window open", newer, w.open())
		}
		left := w.abandon(began)
		if left != hold || w.open() {
			t.Fatalf("the abandoned window answered the hold %v and open=%t, want its own hold and the window closed", left, w.open())
		}
		holds.releaseFor(c, left)
		if lock.released != 1 || holds.held(key) {
			t.Errorf("the abandoned window's hold was released %d times and is still taken: %t", lock.released, holds.held(key))
		}
		c.end()
		if lock.released != 1 || len(c.errs) > 0 {
			t.Errorf("the case's end released the abandoned window's hold again: released=%d errs=%q", lock.released, c.errs)
		}
		if _, _, err := w.snapshot(began.Add(2*time.Second), holds.held(key)); err == nil {
			t.Error("a snapshot after the abandoned window opened a window no opener readied")
		}
		never := &identifierFakeSweepLock{marks: []identifierSweepMark{mark(41, nil)}}
		ended := &identifierFakeRelayCase{name: t.Name() + "/ended"}
		if _, err := holds.takeFor(ended, key, "B-reply before probe", opener(never, &opened)); err != nil {
			t.Fatal(err)
		}
		ended.end()
		if never.released != 1 || holds.held(key) {
			t.Errorf("a hold whose window never closed was released %d times as its case ended and is still taken: %t", never.released, holds.held(key))
		}
	})
	t.Run("a-window-another-stacks-opener-readied-takes-the-hold-that-opener-released", func(t *testing.T) {
		const key, label = "127.0.0.1:5432/shared", "keyed/client/inflight"
		holds := &identifierSweepHoldRegistry{byKey: map[string]*identifierSweepHold{}}
		lock := &identifierFakeSweepLock{marks: []identifierSweepMark{mark(41, nil)}}
		var opened int
		c := &identifierFakeRelayCase{name: t.Name()}
		take := func(label string) (*identifierSweepHold, error) {
			return holds.takeFor(c, key, label, opener(lock, &opened))
		}
		refuse := func(string) (*identifierSweepHold, error) {
			t.Fatal("a window that needs no hold of its own took one")
			return nil, nil
		}
		at := func(seconds int) func() time.Time {
			return func() time.Time { return began.Add(time.Duration(seconds) * time.Second) }
		}
		// H's opener takes the hold and readies its own window with it and B's, on the same
		// database, with none (heldWindows); H's window opens and closes before B's opens.
		first, err := take(label)
		if err != nil || first == nil {
			t.Fatalf("the opener's hold: %v %v", first, err)
		}
		var h, b identifierWindowState
		h.ready(label, began, identifierWindowSpanBound, first)
		b.ready(label, began, identifierWindowSpanBound, nil)
		if _, _, err := h.snapshot(began, holds.held(key)); err != nil {
			t.Fatal(err)
		}
		_, released, err := h.snapshot(began.Add(time.Second), holds.held(key))
		if err != nil {
			t.Fatal(err)
		}
		holds.releaseFor(c, released)
		took, err := b.holdFor(holds.held(key), take, at(3))
		if err != nil || !took || opened != 2 || !holds.held(key) {
			t.Fatalf("B's window took the hold: took=%t opened=%d held=%t err=%v, want a hold of its own", took, opened, holds.held(key), err)
		}
		if _, _, err := b.snapshot(began.Add(4*time.Second), took); err != nil || !b.open() {
			t.Fatalf("B's window did not open under the hold it took: open=%t err=%v", b.open(), err)
		}
		span, own, err := b.snapshot(began.Add(5*time.Second), holds.held(key))
		if err != nil || own == nil || own == first || span == nil || span.span != 2*time.Second {
			t.Fatalf("B's window closed with span %+v and hold %p (the opener's %p), err %v, want its own hold and a span from its take", span, own, first, err)
		}
		holds.releaseFor(c, own)
		if holds.held(key) || lock.released != 2 {
			t.Errorf("B's close left the hold taken=%t, released %d times, want 2", holds.held(key), lock.released)
		}
		// A held database, an opener's own window and a window no opener readied take nothing.
		var underHold identifierWindowState
		underHold.ready(label, began, identifierWindowSpanBound, nil)
		if took, err := underHold.holdFor(true, refuse, at(6)); !took || err != nil {
			t.Errorf("a window opening under a taken hold answered took=%t err=%v", took, err)
		}
		var lost identifierWindowState
		lost.ready(label, began, identifierWindowSpanBound, &identifierSweepHold{key: key, label: label})
		if took, _ := lost.holdFor(false, refuse, at(6)); took {
			t.Error("an opener's window whose hold is gone took another")
		}
		var unreadied identifierWindowState
		if took, _ := unreadied.holdFor(false, refuse, at(6)); took {
			t.Error("a window no opener readied took the hold")
		}
		c.end()
	})
	t.Run("a-nested-window-takes-no-second-hold", func(t *testing.T) {
		const key = "127.0.0.1:5432/nested"
		holds := &identifierSweepHoldRegistry{byKey: map[string]*identifierSweepHold{}}
		outerLock := &identifierFakeSweepLock{marks: []identifierSweepMark{mark(41, nil)}}
		var outerOpened, innerOpened int
		outer, err := holds.take(key, "W before r01/lone-cr", opener(outerLock, &outerOpened))
		if err != nil || outer == nil {
			t.Fatalf("taking the outer hold answered hold=%v err=%v", outer, err)
		}
		inner, err := holds.take(key, "W main-control r01/lone-cr", opener(&identifierFakeSweepLock{marks: []identifierSweepMark{mark(41, nil)}}, &innerOpened))
		if inner != nil || err != nil || innerOpened != 0 {
			t.Errorf("a window inside another's hold took hold=%v err=%v, opening %d locks, want none", inner, err, innerOpened)
		}
		var steps []string
		hold, readyAt, err := identifierWindowReadiness{
			nested: true,
			settle: func(label string) error { steps = append(steps, "settle "+label); return nil },
			hold: func(string) (*identifierSweepHold, error) {
				steps = append(steps, "hold")
				return nil, nil
			},
			owed:    func() (identifierOwed, error) { steps = append(steps, "owed"); return nil, nil },
			logOwed: func(string, identifierOwed, error) { steps = append(steps, "log") },
			now:     func() time.Time { steps = append(steps, "now"); return began },
		}.ready("W main-control r01/lone-cr")
		if hold != nil || !readyAt.IsZero() || err != nil || !slices.Equal(steps, []string{"settle W main-control r01/lone-cr"}) {
			t.Errorf("a nested window answered hold=%v readyAt=%s err=%v after the steps %q, want only its settle", hold, readyAt, err, steps)
		}
		var w identifierWindowState
		w.ready("W before r01/lone-cr/paired GET", began, identifierWindowSpanBound, inner)
		if _, _, err := w.snapshot(began, holds.held(key)); err != nil {
			t.Fatalf("a window inside the outer hold did not open: %v", err)
		}
		if _, released, err := w.snapshot(began.Add(time.Second), holds.held(key)); released != nil || err != nil {
			t.Errorf("the nested window's close answered the hold %v and err=%v, want none of its own", released, err)
		}
		if !holds.held(key) || outerLock.released != 0 {
			t.Errorf("the nested window's close let the outer hold go: held=%t released=%d", holds.held(key), outerLock.released)
		}
		if err := holds.release(outer); err != nil || outerLock.released != 1 || holds.held(key) {
			t.Errorf("the outer window's release answered %v, released %d times, held=%t", err, outerLock.released, holds.held(key))
		}
		if next, err := holds.take(key, "W before r02/lone-cr", opener(&identifierFakeSweepLock{marks: []identifierSweepMark{mark(41, nil)}}, &outerOpened)); next == nil || err != nil || outerOpened != 2 {
			t.Errorf("the next window after the outer hold's release took hold=%v err=%v with %d locks opened, want a hold of its own", next, err, outerOpened)
		}
	})
	t.Run("a-sweep-write-inside-a-held-window-fails-naming-its-table", func(t *testing.T) {
		const key, label = "127.0.0.1:5432/written", "H-reply before probe"
		swept := identifierSuggestionJudgment{swept: true, outcome: "ignored"}
		for _, c := range []struct {
			name    string
			at, end identifierSweepMark
			names   []string
		}{
			{"the-cursor-moved", mark(41, nil), mark(42, nil), []string{"suggestion_outcome_cursor"}},
			{"a-first-pass-set-the-cursor", identifierSweepMark{present: true}, mark(42, nil), []string{"suggestion_outcome_cursor"}},
			{"a-suggestion-swept", mark(41, map[string]identifierSuggestionJudgment{"a": unjudged}), mark(41, map[string]identifierSuggestionJudgment{"a": swept}), []string{"write_suggestions"}},
			{"an-outcome-changed", mark(41, map[string]identifierSuggestionJudgment{"a": swept}), mark(41, map[string]identifierSuggestionJudgment{"a": {swept: true, outcome: "acted_on"}}), []string{"write_suggestions"}},
			{"a-request-suggestion-the-sweep-judged", mark(41, nil), mark(41, map[string]identifierSuggestionJudgment{"b": swept}), []string{"write_suggestions"}},
			{"a-request-suggestion-and-a-cascade", mark(41, map[string]identifierSuggestionJudgment{"a": swept}), mark(41, map[string]identifierSuggestionJudgment{"b": unjudged}), nil},
			{"a-database-without-the-cursor", identifierSweepMark{}, identifierSweepMark{}, nil},
		} {
			t.Run(c.name, func(t *testing.T) {
				holds := &identifierSweepHoldRegistry{byKey: map[string]*identifierSweepHold{}}
				lock := &identifierFakeSweepLock{marks: []identifierSweepMark{c.at, c.end}}
				var opened int
				hold, err := holds.take(key, label, opener(lock, &opened))
				if err != nil {
					t.Fatal(err)
				}
				err = holds.release(hold)
				if lock.released != 1 {
					t.Errorf("the hold's lock was released %d times, want once", lock.released)
				}
				if len(c.names) == 0 {
					if err != nil {
						t.Errorf("a window the sweep wrote nothing in failed: %v", err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), `"`+label+`"`) {
					t.Fatalf("a window the sweep wrote in did not fail naming it: %v", err)
				}
				for _, table := range c.names {
					if !strings.Contains(err.Error(), table) {
						t.Errorf("the failure %q does not name the table %s", err, table)
					}
				}
			})
		}
	})
	t.Run("a-hold-lost-before-its-window-closed-fails-naming-the-window", func(t *testing.T) {
		const key, label = "127.0.0.1:5432/lost", "H-reply before probe"
		holds := &identifierSweepHoldRegistry{byKey: map[string]*identifierSweepHold{}}
		lock := &identifierFakeSweepLock{marks: []identifierSweepMark{mark(41, nil)}, lost: errors.New("read the suggestion outcome cursor: conn closed")}
		var opened int
		hold, err := holds.take(key, label, opener(lock, &opened))
		if err != nil {
			t.Fatal(err)
		}
		err = holds.release(hold)
		if err == nil || !strings.Contains(err.Error(), `"`+label+`"`) || !strings.Contains(err.Error(), "lost") {
			t.Fatalf("a hold lost before its window closed did not fail naming the window: %v", err)
		}
		if lock.released != 1 {
			t.Errorf("the lost hold's lock was released %d times, want once", lock.released)
		}
		if holds.held(key) {
			t.Error("the lost hold is still registered on its database")
		}
	})
	t.Run("readying-a-window", func(t *testing.T) {
		const label = "H-r4p POST"
		readAt := began.Add(time.Minute)
		settleFailed := errors.New("H-r4p quiesce (H-r4p POST) timed out after 1m0s; still busy: Legion facts events cursor (issue_facts_cursor) at event 41, before the newest event 42")
		holdFailed := errors.New("lock suggestion_outcome_cursor within 1m0s: context deadline exceeded")
		readFailed := errors.New("read what the suggestion outcome sweep owes: connection reset")
		taken := &identifierSweepHold{key: "127.0.0.1:5432/readied", label: label}
		for _, c := range []struct {
			name   string
			settle error
			hold   *identifierSweepHold
			taking error
			owed   identifierOwed
			read   error
			steps  []string
			fails  error
		}{
			{"a-settle-that-gives-up", settleFailed, nil, nil, nil, nil, []string{"settle " + label}, settleFailed},
			{"a-hold-that-cannot-be-taken", nil, nil, holdFailed, nil, nil, []string{"settle " + label, "hold " + label}, holdFailed},
			{"work-the-sweep-has-yet-to-do-is-logged", nil, taken, nil, identifierSuggestionOwed(true, 2, 1), nil,
				[]string{"settle " + label, "hold " + label, "now", "owed", "log events past the suggestion outcome cursor: 2; write_suggestions not swept: 1"}, nil},
			{"a-read-that-fails-is-logged", nil, taken, nil, nil, readFailed, []string{"settle " + label, "hold " + label, "now", "owed", "log unread"}, nil},
			{"another-window-hold", nil, nil, nil, identifierSuggestionOwed(true, 0, 0), nil, []string{"settle " + label, "hold " + label, "now", "owed", "log nothing"}, nil},
		} {
			t.Run(c.name, func(t *testing.T) {
				var steps []string
				hold, readyAt, err := identifierWindowReadiness{
					settle: func(label string) error {
						steps = append(steps, "settle "+label)
						return c.settle
					},
					hold: func(label string) (*identifierSweepHold, error) {
						steps = append(steps, "hold "+label)
						return c.hold, c.taking
					},
					owed: func() (identifierOwed, error) {
						steps = append(steps, "owed")
						return c.owed, c.read
					},
					logOwed: func(_ string, owed identifierOwed, err error) {
						found := "nothing"
						if names := owed.names(); err != nil {
							found = "unread"
						} else if len(names) > 0 {
							found = strings.Join(names, "; ")
						}
						steps = append(steps, "log "+found)
					},
					now: func() time.Time {
						steps = append(steps, "now")
						return readAt
					},
				}.ready(label)
				if !slices.Equal(steps, c.steps) {
					t.Errorf("readying the window took the steps %q, want %q", steps, c.steps)
				}
				if c.fails != nil {
					if !errors.Is(err, c.fails) || hold != nil {
						t.Errorf("readying the window answered hold=%v err=%v, want no hold and %v", hold, err, c.fails)
					}
					return
				}
				if err != nil || hold != c.hold || !readyAt.Equal(readAt) {
					t.Errorf("readying the window answered hold=%v readyAt=%s err=%v, want the hold taken, %s and no failure", hold, readyAt, err, readAt)
				}
			})
		}
	})
	t.Run("a-window-past-its-bound-is-logged-not-failed", func(t *testing.T) {
		taken := &identifierSweepHold{key: "127.0.0.1:5432/late", label: "H-reply before probe"}
		var w identifierWindowState
		w.ready("H-reply before probe", began, identifierWindowSpanBound, taken)
		if _, _, err := w.snapshot(began.Add(time.Second), true); err != nil {
			t.Fatal(err)
		}
		span, hold, err := w.snapshot(began.Add(identifierWindowSpanBound+time.Millisecond), true)
		if err != nil || span == nil || span.span != identifierWindowSpanBound+time.Millisecond || span.bound != identifierWindowSpanBound || hold != taken {
			t.Errorf("the closing snapshot of a window past its bound answered span=%+v hold=%v err=%v, want its span from the hold, its bound, its hold and no failure", span, hold, err)
		}
	})
	t.Run("a-hold-names-its-database-by-server-and-name", func(t *testing.T) {
		key := func(url string) string {
			t.Helper()
			k, err := identifierSweepHoldKey(url)
			if err != nil {
				t.Fatal(err)
			}
			return k
		}
		a := key("postgres://dispatch:secret@127.0.0.1:5432/dispatch_test_a?sslmode=disable&connect_timeout=5")
		if b := key("postgres://dispatch@127.0.0.1:5432/dispatch_test_a?sslmode=disable"); a != b {
			t.Errorf("two URLs of one database name it %q and %q", a, b)
		}
		if other := key("postgres://dispatch:secret@127.0.0.1:5432/dispatch_test_b?sslmode=disable"); other == a {
			t.Errorf("two databases are both named %q", a)
		}
		if _, err := identifierSweepHoldKey("postgres://127.0.0.1:5432/%zz"); err == nil {
			t.Error("a URL that does not parse named a database")
		}
	})
}

func init() {
	registerIdentifierFamily(identifierFamilyHook{
		Name:        "suggestion-sweep-hold",
		Modes:       []string{idRefModeComplete, idRefModeProduction},
		Implemented: true,
		Run:         runIdentifierSweepHoldFamily,
	})
}

// identifierSweepHoldProject is the project the suggestion-sweep-hold family's window creates, so
// the window writes events the suggestion outcome sweep owes a pass.
const identifierSweepHoldProject = "SWHOLD"

// runIdentifierSweepHoldFamily proves on one stack of H (P in production mode), on a database of
// its own, that a pass of the suggestion outcome sweep that comes due inside a held probe window
// waits on the window's hold and lands after the window's closing snapshot. Inside the window a
// request writes events, which wake the sweep; the case waits until a backend's `select ... for
// update` of the cursor waits on a lock the hold's connection blocks (pg_locks, pg_blocking_pids),
// reads the closing snapshot, which releases the hold, and then waits until that backend's lock
// wait ends and the cursor passes the window's newest event. Both snapshots read the cursor's row,
// which must not change between them. While the pass waits, the hold's backend holds no snapshot
// (backend_xmin null), so no CREATE INDEX CONCURRENTLY waits on it.
func runIdentifierSweepHoldFamily(t *testing.T, h *identifierRefusalsHarness) {
	stack := startIdentifierRoleStackWith(t, h.Inputs.Head.Role+"-sweep-hold", h.Inputs.Head, h.Rig, identifierStackOptions{DatabaseURL: storetest.Empty(t)})
	t.Cleanup(func() { stack.stop(t) })
	t.Run("a-pass-due-inside-a-held-window-lands-after-it", func(t *testing.T) {
		identifierInventoryNoWToB(t, "the live proof of the sweep hold runs one stack of the head build")
		ctx := context.Background()
		passBound := identifierSuggestionSettle + identifierSuggestionPassGrace
		label := stack.Role + " before a pass of the suggestion outcome sweep"
		tables := []string{"suggestion_outcome_cursor"}
		stack.openWindow(t, label)
		before := captureEffectSnapshot(t, ctx, stack.Pool, stack.Probes, tables)
		stack.windowMu.Lock()
		hold := stack.window.hold
		stack.windowMu.Unlock()
		var lock *identifierPGSweepLock
		if hold != nil {
			lock, _ = hold.lock.(*identifierPGSweepLock)
		}
		if lock == nil || lock.tx == nil {
			t.Fatalf("%s: the window %q holds no lock of the cursor table of its own", stack.Role, label)
		}
		holdPID := int64(lock.conn.PgConn().PID())
		stack.ensureSeedProject(t, identifierSweepHoldProject)
		var newest int64
		if err := stack.Pool.QueryRow(ctx, `SELECT max(id) FROM events`).Scan(&newest); err != nil {
			t.Fatalf("%s read the newest event: %v", stack.Role, err)
		}
		var passPID int64
		r4PreparedPoll(t, label+": a pass of the suggestion outcome sweep waiting on the hold", passBound, func() (string, bool) {
			err := stack.Pool.QueryRow(ctx, `
				SELECT a.pid
				FROM pg_stat_activity a
				JOIN pg_locks l ON l.pid = a.pid AND NOT l.granted AND l.relation = 'suggestion_outcome_cursor'::regclass
				WHERE a.datname = current_database() AND a.wait_event_type = 'Lock'
					AND a.query ILIKE '%suggestion_outcome_cursor%for update%'
					AND $1::int = ANY(pg_blocking_pids(a.pid))
				LIMIT 1`, holdPID).Scan(&passPID)
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Sprintf("no backend waits on the hold's connection %d", holdPID), false
			}
			if err != nil {
				t.Fatalf("%s read the backends waiting on the hold: %v", stack.Role, err)
			}
			return "", true
		})
		var xminHeld bool
		if err := stack.Pool.QueryRow(ctx, `SELECT backend_xmin IS NOT NULL FROM pg_stat_activity WHERE pid = $1`, holdPID).Scan(&xminHeld); err != nil {
			t.Fatalf("%s read the hold's backend_xmin: %v", stack.Role, err)
		}
		if xminHeld {
			t.Errorf("%s: the hold's connection %d holds a snapshot (backend_xmin set) while the window %q is open, so a concurrent index build waits on it", stack.Role, holdPID, label)
		}
		after := captureEffectSnapshot(t, ctx, stack.Pool, stack.Probes, tables)
		cursorAt := func(snap identifierEffectSnapshot) string {
			for _, row := range identifierSnapshotRowsOf(snap, "suggestion_outcome_cursor") {
				text, _ := identifierLeafText(row["event_id"])
				return text
			}
			return ""
		}
		if opened, closed := cursorAt(before), cursorAt(after); opened != closed {
			t.Errorf("%s: the suggestion outcome cursor moved inside the held window, from %q at its opening snapshot to %q at its closing one", stack.Role, opened, closed)
		}
		r4PreparedPoll(t, label+": the waiting pass going on once the window released the hold", r4WindowSettleBound, func() (string, bool) {
			var waiting bool
			if err := stack.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE pid = $1::int AND NOT granted)`, passPID).Scan(&waiting); err != nil {
				t.Fatalf("%s read the locks backend %d waits on: %v", stack.Role, passPID, err)
			}
			return fmt.Sprintf("backend %d still waits on a lock", passPID), !waiting
		})
		r4PreparedPoll(t, label+": the suggestion outcome cursor passing the window's newest event", passBound, func() (string, bool) {
			var cursor *int64
			if err := stack.Pool.QueryRow(ctx, `SELECT event_id FROM suggestion_outcome_cursor`).Scan(&cursor); err != nil {
				t.Fatalf("%s read the suggestion outcome cursor: %v", stack.Role, err)
			}
			if cursor == nil {
				return fmt.Sprintf("the cursor is unset, the window's newest event %d", newest), false
			}
			return fmt.Sprintf("the cursor at %d, the window's newest event %d", *cursor, newest), *cursor >= newest
		})
	})
}

// compactionsDue is what a settle reads of each document of the stack that holds rows after its
// first (identifierCompactionDoc), against the database's clock, which the queue and the tail rule
// read row ages by (docs' checkCompaction and foldPointSQL), and over the rows at or below each
// document's head, which a compaction folds under: how long until it is due
// (identifierCompactionDueIn); which of those rows were created at or after serving, when the stack's
// serving process registered (servingSince), and so are that process's writes, its newest write of
// the document the one that left its room resident; and how many rows were created a tail before
// that newest write plus identifierRoomIdleTimeout, the earliest moment its room's eviction
// compacts it, and how many a tail before that write plus identifierRoomIdleTimeout and
// identifierRoomIdleSweep, the latest (identifierNextCompaction).
func (s *identifierRoleStack) compactionsDue(ctx context.Context, serving time.Time) (map[string]identifierCompactionDoc, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT artifact_id::text, array_agg(age ORDER BY age_rank) FILTER (WHERE later AND age_rank <= $1),
			extract(epoch FROM now() - min(created_at) FILTER (WHERE later AND created_at >= $2))::float8,
			max(created_at) FILTER (WHERE created_at >= $2),
			extract(epoch FROM now() - max(created_at) FILTER (WHERE created_at >= $2))::float8,
			count(*) FILTER (WHERE created_at < written_last + make_interval(secs => $3)),
			count(*) FILTER (WHERE created_at < written_last + make_interval(secs => $4))
		FROM (
			SELECT artifact_id, created_at, later, extract(epoch FROM now() - created_at)::float8 AS age,
				row_number() OVER (PARTITION BY artifact_id, later ORDER BY created_at, version) AS age_rank,
				max(created_at) FILTER (WHERE created_at >= $2) OVER (PARTITION BY artifact_id) AS written_last
			FROM (
				SELECT u.artifact_id, u.version, u.created_at,
					u.version > (SELECT min(f.version) FROM doc_updates f WHERE f.artifact_id = u.artifact_id) AS later
				FROM doc_updates u
				WHERE u.version <= coalesce(
					(SELECT c.ceiling FROM doc_checkpoints c WHERE c.artifact_id = u.artifact_id),
					(SELECT max(m.version) FROM doc_updates m WHERE m.artifact_id = u.artifact_id),
					0)
			) stored
		) ranked
		GROUP BY artifact_id
		HAVING bool_or(later)`, identifierCompactMinRows, serving, (identifierRoomIdleTimeout - identifierCompactTail).Seconds(),
		(identifierRoomIdleTimeout + identifierRoomIdleSweep - identifierCompactTail).Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	docs := map[string]identifierCompactionDoc{}
	for rows.Next() {
		var artifact string
		var seconds []float64
		var firstWritten, lastWrittenAgo *float64
		var lastWritten *time.Time
		var evictionRows, lateEvictionRows int64
		if err := rows.Scan(&artifact, &seconds, &firstWritten, &lastWritten, &lastWrittenAgo, &evictionRows, &lateEvictionRows); err != nil {
			return nil, err
		}
		ages := make([]time.Duration, len(seconds))
		for i, age := range seconds {
			ages[i] = time.Duration(age * float64(time.Second))
		}
		dueIn, ok := identifierCompactionDueIn(ages)
		if !ok {
			continue
		}
		doc := identifierCompactionDoc{DueIn: dueIn}
		if firstWritten != nil && lastWritten != nil && lastWrittenAgo != nil {
			doc.Written, doc.FirstWritten = true, time.Duration(*firstWritten*float64(time.Second))
			doc.LastWritten, doc.LastWrittenAgo = *lastWritten, time.Duration(*lastWrittenAgo*float64(time.Second))
			doc.EvictionFolds, doc.EvictionMayFold = evictionRows >= 2, lateEvictionRows >= 2
		}
		docs[artifact] = doc
	}
	return docs, rows.Err()
}

func (s *identifierRoleStack) credentialHeaders(t *testing.T, kind identifierCredentialKind, method, path string) http.Header {
	t.Helper()
	h := http.Header{}
	switch kind {
	case credPersonCookie:
		h.Set("Cookie", s.Creds.PersonCookie.Name+"="+s.Creds.PersonCookie.Value)
		h.Set("Origin", idRefCanonicalOrigin)
	case credPersonalPerson:
		h.Set("Authorization", "Bearer "+s.Creds.PersonalPersonToken)
	case credPersonalSettings:
		h.Set("Authorization", "Bearer "+s.Creds.PersonalSettingsToken)
	case credPersonalRead:
		h.Set("Authorization", "Bearer "+s.Creds.PersonalReadToken)
	case credBrokerPerson:
		signed := s.Rig.agentCaller.Signed(t, method, idRefCanonicalOrigin+path, s.Rig.brokerPersonToken)
		h.Set("Authorization", signed.Header.Get("Authorization"))
		h.Set("DPoP", signed.Header.Get("DPoP"))
	case credSharedAgent:
		h.Set("Authorization", "Bearer "+dispatchTestAgentToken)
	case credUnauthenticated:
	default:
		t.Fatalf("unknown credential kind %q", kind)
	}
	return h
}

// resignProof signs h's DPoP proof again for method and path, with the token its DPoP
// Authorization presents. A proof is dated and spent once: Dispatch refuses one whose iat is more
// than ciphertoken.ProofLifespan plus ProofClockSkew old, or one it has accepted before, 401
// BROKER_TOKEN_PROOF_INVALID.
func (s *identifierRoleStack) resignProof(t *testing.T, method, path string, h http.Header) {
	t.Helper()
	token, ok := strings.CutPrefix(h.Get("Authorization"), "DPoP ")
	if !ok {
		t.Fatalf("headers carry a DPoP proof but no DPoP Authorization")
	}
	signed := s.Rig.agentCaller.Signed(t, method, idRefCanonicalOrigin+path, token)
	h.Set("Authorization", signed.Header.Get("Authorization"))
	h.Set("DPoP", signed.Header.Get("DPoP"))
}

func (s *identifierRoleStack) sendBuilt(t *testing.T, req identifierBuiltRequest) (httpAnswer, identifierTimeWindow, []string) {
	t.Helper()
	ans, _, win, lines, _ := s.sendBuiltWitnessed(t, req)
	return ans, win, lines
}

func (s *identifierRoleStack) sendBuiltWithTE(t *testing.T, req identifierBuiltRequest) (httpAnswer, []string, identifierTimeWindow, []string) {
	t.Helper()
	ans, te, win, lines, _ := s.sendBuiltWitnessed(t, req)
	return ans, te, win, lines
}

// sendBuiltWitnessed is sendBuiltWithTE with the witness of each mapped clock value the answer can
// carry (identifierMappedClockPaths): the producer's clock read just before the request is written
// and just after its whole answer is read, so the access-log wait widens no witness.
func (s *identifierRoleStack) sendBuiltWitnessed(t *testing.T, req identifierBuiltRequest) (httpAnswer, []string, identifierTimeWindow, []string, map[string]identifierClockValue) {
	t.Helper()
	identifierInventoryPhase(t, "request")
	phases := newIdentifierPhases()
	defer func() { t.Logf("send-phases: role=%s case=%s method=%s %s", s.Role, t.Name(), req.Method, phases) }()
	for _, tok := range req.SideTokens {
		identifierInventoryProtect(tok.Left, tok.Right)
	}
	s.Rig.protectSent(req)
	s.Rig.noteLoneCRSend(t.Name(), s.Role, req)
	if !s.githubWindowStart.IsZero() && time.Since(s.githubWindowStart) >= 10*time.Minute {
		t.Fatalf("%s App entry group exceeded its 10m rate-reading window", s.Role)
	}
	if req.ExchangeHook.Read != nil && req.ExchangeHook.Key == "" {
		t.Fatalf("%s %s %s: an exchange hook needs the key every build of its case shares", s.Role, req.Method, req.Path)
	}
	at := time.Now()
	// The capture's own settle has 120 s and the lead of its window's bound, and a run of
	// compactions falling due less than that lead apart keeps it busy past both. This settle has
	// no such limit and one identifierReadyLeadMargin more lead, so it waits such a run out and the
	// capture's settle that follows within that margin owes no compaction. A capture nested in an
	// open window settles with no lead, under that window's readying.
	if req.inventoryEffects != nil && !s.windowOpenOnDatabase() {
		s.quiesceFor(t, s.Role+" before inventory capture", cmp.Or(req.WindowBound, identifierWindowSpanBound)+identifierReadyLeadMargin)
		identifierInventoryPhase(t, "request")
		at = phases.since("pre-settle", at)
	}
	// Every request meets the stack's fixture sessions freshly registered, as the same request
	// does on each other build. The renewal is done before the window opens and writes nothing
	// inside it: here only where no settle has renewed them since the stack's last request
	// (identifierFixtureRenewalDue), since a caller that settled and then took its own before
	// snapshot has opened its window already; the capture's settle and before snapshot follow it.
	// A session of the case's own that the request acts as (Renew) is registered again after them,
	// so the window's check and its clearance below hold for that renewal too.
	s.listenerSessionsMu.Lock()
	due := identifierFixtureRenewalDue(s.fixtureRenewedAt, s.lastSentAt)
	s.listenerSessionsMu.Unlock()
	if due {
		s.renewFixtureSessions(t)
	}
	at = phases.since("fixture-renewal", at)
	s.listenerSessionsMu.Lock()
	renewedAt := s.fixtureRenewedAt
	s.listenerSessionsMu.Unlock()
	if req.Renew != nil {
		req.Renew(t)
		renewedAt = time.Now()
		at = phases.since("case-renewal", at)
	}
	// The capture's waits come before the credential is signed, so a DPoP proof is as fresh as
	// the request it signs. A builder signs the proof it puts in req.Headers when the case is
	// built, before the caller's quiesce, whose wait for owed session reaps can outlast the
	// proof's window, so that proof is signed again here. What the request's own credential writes
	// (identifierOwnRequestTablesOf) joins the compared set of its capture; its read list
	// (ReadTables) is read beside that set and stays outside it.
	var windowOpen time.Time
	if req.inventoryEffects != nil {
		tables := append(slices.Clone(req.ExtraTables), identifierOwnRequestTablesOf(req)...)
		// No process has answered a fresh broker token before this window, so the capture waits out
		// no earlier introspection for it; the window's own introspection of it is checked instead.
		introspects := identifierPresentsBrokerToken(req) && req.FreshBrokerToken == ""
		capture := s.beginInventoryEffectCapture(t, tables, req.ReadTables, introspects, cmp.Or(req.WindowBound, identifierWindowSpanBound))
		at = phases.since("capture-settle", at)
		phases.note("capture-settle", capture.waits.String()+" "+capture.kept.String())
		if capture.readied {
			s.logSuggestionDrain(t, "inventory before request", capture.owed, capture.owedErr)
		}
		s.logPartitionSettle(t, "inventory before request", capture.partitions)
		windowOpen = capture.before.At
		if req.priorState != nil && capture.failure == nil {
			*req.priorState = capture.before
		}
		if req.writerTerms != nil && capture.failure == nil {
			req.writerTerms.read(s.DatabaseURL)
		}
		defer func() {
			finishAt := time.Now()
			delta, guard, closedAt := s.finishInventoryEffectCapture(capture, identifierDeclaredTables(req), tables, req.ReadTables)
			phases.since("capture-finish", finishAt)
			if !closedAt.IsZero() && !capture.readyAt.IsZero() {
				s.logWindowSpan(t, identifierWindowSpan{label: "inventory capture", span: closedAt.Sub(capture.readyAt), bound: capture.bound})
			}
			*req.inventoryEffects = *delta
			req.inventoryEffects.MigratedAt = identifierMigrationSpan(s.DatabaseURL)
			if req.FreshBrokerToken != "" && identifierRequestEffectsObserved(delta) {
				if err := identifierFreshBrokerAnswer(delta, req.FreshBrokerToken); err != nil {
					t.Errorf("%s %s %s (%s): %v", s.Role, req.Method, req.Path, req.UserAgent, err)
				}
			}
			if len(guard) > 0 {
				t.Errorf("%s %s: tables outside the compared set changed in the request's capture window:\n  %s", s.Role, req.Method, strings.Join(guard, "\n  "))
			}
		}()
	}
	h := s.credentialHeaders(t, req.Credential, req.Method, req.Path)
	if req.FreshBrokerToken != "" {
		h.Set("Authorization", "DPoP "+req.FreshBrokerToken)
		s.resignProof(t, req.Method, req.Path, h)
	}
	for k, vals := range req.Headers {
		h[k] = slices.Clone(vals)
	}
	if req.Headers.Get("DPoP") != "" {
		s.resignProof(t, req.Method, req.Path, h)
	}
	if req.UserAgent != "" {
		h.Set("User-Agent", req.UserAgent)
	}
	if req.IdempotencyKey != "" {
		h.Set("Idempotency-Key", req.IdempotencyKey)
	}
	s.logFixtureSessions(t, req)
	at = phases.since("fixture-listing", at)
	if windowOpen.IsZero() {
		testwait.Until(t, "the clock to pass the last renewal by the window's margin", func() (time.Duration, bool) {
			left := identifierFixtureRenewalClearance(renewedAt, time.Now())
			return left, left == 0
		})
		at = phases.since("clearance", at)
	}
	settle := req.SettleIdentity && identifierIdentityCached[req.Credential]
	var usedBefore *string
	if settle {
		s.settleIdentity(t, req.Credential)
		usedBefore = s.tokenLastUse(t, req.Credential)
		at = phases.since("identity-settle", at)
	}
	s.readAroundExchange(t, req, identifierBeforeExchange)
	at = phases.since("exchange-read", at)
	beforeLogLen := len(s.Process.Output.String())
	winStart := time.Now().UTC().Add(-identifierWindowMargin)
	if windowOpen.IsZero() {
		windowOpen = winStart
	}
	if err := identifierFixtureRenewalPrecedes(renewedAt, windowOpen, req.Renew != nil); err != nil {
		t.Errorf("%s %s: %v", s.Role, req.Method, err)
	}
	bracket := s.beginClockBracket(t, req.Method, req.Path)
	ans, te := doHTTPRequestWithTE(t, s.DirectHTTP, req.Method, s.Process.url(req.Path), idRefCanonicalHost, h, req.Body)
	bracket.exchanged(h, te)
	clocks := bracket.end(t)
	winEnd := time.Now().UTC().Add(identifierWindowMargin)
	at = phases.since("request", at)
	s.listenerSessionsMu.Lock()
	s.lastSentAt = time.Now()
	if identifierIdentityCached[req.Credential] {
		if s.identitySent == nil {
			s.identitySent = map[identifierCredentialKind]identifierIdentityUse{}
		}
		s.identitySent[req.Credential] = identifierIdentityUse{at: s.lastSentAt, method: req.Method, route: req.Path, userAgent: req.UserAgent}
	}
	s.listenerSessionsMu.Unlock()
	if settle {
		usedAfter := s.tokenLastUse(t, req.Credential)
		identifierIdentityReads.note(req.UserAgent, winStart, identifierIdentityRead{Settled: true, UseWritten: (usedBefore == nil) != (usedAfter == nil) || usedBefore != nil && *usedBefore != *usedAfter})
	}
	s.readAroundExchange(t, req, identifierAfterExchange)
	if req.UserAgent != "" {
		identifierAwait(identifierAccessLineBound, func() bool {
			out := s.Process.Output.String()
			return beforeLogLen <= len(out) && strings.Contains(out[beforeLogLen:], req.UserAgent)
		})
	}
	phases.since("access-line", at)
	out := s.Process.Output.String()
	var slice string
	if beforeLogLen <= len(out) {
		slice = out[beforeLogLen:]
	}
	parsed, err := parseDispatchLogOutput([]byte(slice))
	if err != nil {
		t.Fatalf("%s parse request logs: %v", s.Role, err)
	}
	return ans, te, identifierTimeWindow{Start: winStart, End: winEnd}, parsed.AllLines, clocks
}

// identifierIdentityCached are the credentials the identity cache keeps an answer for: the
// person's sign-in cookie, by login, and each personal token, by its hash (identity/cache.go:63-71
// at B d00d0711).
var identifierIdentityCached = map[identifierCredentialKind]bool{credPersonCookie: true, credPersonalPerson: true, credPersonalRead: true, credPersonalSettings: true}

// identifierIdentityRead is what a settled send (identifierBuiltRequest.SettleIdentity) knows of
// the identity statements its request ran: Settled, that the cache held no answer for its
// credential, so the request read it; and UseWritten, that a personal token's last use moved
// across the exchange, the write a read that finds the use due makes (lookUpPersonalToken,
// api/agent_tokens.go:596-636 at B d00d0711).
type identifierIdentityRead struct{ Settled, UseWritten bool }

// identifierIdentityReads holds each settled send's identifierIdentityRead by the request's
// User-Agent and window start, from which its request log reads it (r4OutputsRequestLogOf).
var identifierIdentityReads = &identifierIdentityReadRegistry{byRequest: map[string]identifierIdentityRead{}}

type identifierIdentityReadRegistry struct {
	mu        sync.Mutex
	byRequest map[string]identifierIdentityRead
}

func (r *identifierIdentityReadRegistry) note(userAgent string, windowStart time.Time, read identifierIdentityRead) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.byRequest[userAgent+"\x00"+windowStart.Format(time.RFC3339Nano)] = read
}

// of is the identifierIdentityRead of the request sent with userAgent in the window that starts at
// windowStart, the zero value where no settled send noted one.
func (r *identifierIdentityReadRegistry) of(userAgent string, windowStart time.Time) identifierIdentityRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byRequest[userAgent+"\x00"+windowStart.Format(time.RFC3339Nano)]
}

// settleIdentity waits, where the identity cache keeps kind, until identifierIdentityCacheTTL has
// passed since the last request presenting kind on s ended, so the next such request reads its
// credential afresh: the cache's answer was read inside that request and stands no longer than
// the bound from its read. That last request is the later of sendBuiltWitnessed's own last send
// and the last one the process's access log shows (observeIdentityUses), which a request sent by
// any other path, a client's, a fixture step's or a case's own, reaches too; the send's own record
// covers its line before the process's output pipe has delivered it. A caller that opens a window
// of its own settles before it opens, so the wait falls outside it; sendBuiltWitnessed settles
// again and then finds the bound passed.
func (s *identifierRoleStack) settleIdentity(t *testing.T, kind identifierCredentialKind) {
	t.Helper()
	if !identifierIdentityCached[kind] {
		return
	}
	s.observeIdentityUses()
	s.listenerSessionsMu.Lock()
	sent := s.identitySent[kind]
	s.listenerSessionsMu.Unlock()
	s.identityUsesMu.Lock()
	seen := s.identityUses[kind]
	s.identityUsesMu.Unlock()
	last, untracked := identifierIdentitySettleFrom(sent, seen)
	if untracked {
		t.Logf("identity-settle: role=%s kind=%s last presented by %s %s user_agent=%q at %s, after the harness's own last send (%s %s user_agent=%q) at %s",
			s.Role, kind, seen.method, seen.route, seen.userAgent, seen.at.Format(time.RFC3339Nano), sent.method, sent.route, sent.userAgent, sent.at.Format(time.RFC3339Nano))
	}
	began := time.Now()
	testwait.Until(t, "the identity cache's answer for "+string(kind)+" to end", func() (time.Duration, bool) {
		left := time.Until(last.Add(identifierIdentityCacheTTL))
		return left, left < 0
	})
	if waited := time.Since(began); waited >= 10*time.Millisecond {
		t.Logf("identity-settle-wait: role=%s kind=%s waited=%s", s.Role, kind, waited.Round(time.Millisecond))
	}
}

// identifierIdentityUse is a request that presented a credential the identity cache keeps: when
// it ended and its method, route and User-Agent.
type identifierIdentityUse struct {
	at                       time.Time
	method, route, userAgent string
}

// identifierIdentitySettleFrom is when a settle's wait runs from: the later end of sent, the
// harness's own last send presenting the credential, and seen, the last request the access log
// shows presenting it; untracked is whether seen is later and another request than sent.
func identifierIdentitySettleFrom(sent, seen identifierIdentityUse) (from time.Time, untracked bool) {
	if seen.at.After(sent.at) {
		return seen.at, seen.userAgent != sent.userAgent
	}
	return sent.at, false
}

// identifierIdentityUseOf is the credentials of owner's an access line shows its request
// presenting, with the request, its end the line's time, and false for any other line. The line
// names them as identifierAccessLine says: a personal token as caller_kind token with owner as
// caller, or as credential token:<owner> where a session took the caller, and a sign-in cookie as
// caller_kind user with owner as caller and no credential. It names no token apart from its owner,
// so a personal token's line counts as both personal tokens', which only lengthens a wait.
func identifierIdentityUseOf(line, owner string) ([]identifierCredentialKind, identifierIdentityUse, bool) {
	if !strings.Contains(line, identifierAccessLogMessage) {
		return nil, identifierIdentityUse{}, false
	}
	fields := parseSlogTextLine(line)
	if fields["msg"] != identifierAccessLogMessage {
		return nil, identifierIdentityUse{}, false
	}
	var kinds []identifierCredentialKind
	switch {
	case fields["credential"] == "token:"+owner || fields["caller_kind"] == "token" && fields["caller"] == owner:
		kinds = []identifierCredentialKind{credPersonalPerson, credPersonalRead}
	case fields["caller_kind"] == "user" && fields["caller"] == owner && fields["credential"] == "":
		kinds = []identifierCredentialKind{credPersonCookie}
	default:
		return nil, identifierIdentityUse{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, fields["time"])
	if err != nil {
		return nil, identifierIdentityUse{}, false
	}
	return kinds, identifierIdentityUse{at: at, method: fields["method"], route: fields["route"], userAgent: fields["user_agent"]}, true
}

// observeIdentityUses records, from the access log of s's current process, the last request
// presenting each credential the identity cache keeps: the access line is the one place every
// request reaching the process passes, whatever path sent it. It observes each process once
// (logtest.Buffer.Observe, which gives every line already written and then each new one as it
// arrives), and a restarted process, whose identity cache starts empty, starts the record again.
func (s *identifierRoleStack) observeIdentityUses() {
	if s.Process == nil || s.Process.Process == nil || s.Process.Output == nil {
		return
	}
	output := s.Process.Output
	s.identityUsesMu.Lock()
	if s.identityUsesFrom == output {
		s.identityUsesMu.Unlock()
		return
	}
	s.identityUsesFrom, s.identityUses = output, map[identifierCredentialKind]identifierIdentityUse{}
	s.identityUsesMu.Unlock()
	output.Observe(func(line string) {
		kinds, seen, ok := identifierIdentityUseOf(line, idRefPersonEmail)
		if !ok {
			return
		}
		s.identityUsesMu.Lock()
		defer s.identityUsesMu.Unlock()
		if s.identityUsesFrom != output {
			return
		}
		for _, kind := range kinds {
			if seen.at.After(s.identityUses[kind].at) {
				s.identityUses[kind] = seen
			}
		}
	})
}

// TestIdentifierIdentitySettleWaitsOutEveryLoggedUse holds the identity settle to the last request
// the process's access log shows presenting a credential, whatever path sent it: a CLI request
// presenting the personal token after the harness's own last send moves the settle's start to
// that request's end, so the next send reads the token afresh. The must-fail control is the settle
// from the harness's own send alone, which would end inside the cached answer of the untracked
// request.
func TestIdentifierIdentitySettleWaitsOutEveryLoggedUse(t *testing.T) {
	t.Parallel()
	tracked := time.Date(2026, 12, 23, 13, 16, 50, 0, time.UTC)
	untracked := tracked.Add(3 * time.Second)
	line := func(at time.Time, attrs string) string {
		return `time=` + at.Format(time.RFC3339Nano) + ` level=INFO msg="dispatch: request" method=POST route=/api/v1/issues path=/api/v1/issues ` + attrs + ` status=201`
	}
	s := &identifierRoleStack{Role: "B", Process: &dispatchProcess{Process: &cmdtest.Process{Output: &cmdtest.LockedBuffer{}}}}
	out := s.Process.Output
	_, _ = out.Write([]byte(line(tracked, `caller_kind=session caller=s-1 user_agent=d12-fresh-clean-b credential=token:`+idRefPersonEmail) + "\n"))
	s.observeIdentityUses()
	_, _ = out.Write([]byte(line(untracked, `caller_kind=token caller=`+idRefPersonEmail+` user_agent=dispatch-cli`) + "\n"))
	_, _ = out.Write([]byte(line(untracked.Add(time.Second), `caller_kind=token caller=bob@example.test user_agent=other`) + "\n"))
	_, _ = out.Write([]byte(line(untracked.Add(2*time.Second), `caller_kind=user caller=`+idRefPersonEmail+` user_agent=browser`) + "\n"))
	s.identityUsesMu.Lock()
	token, cookie := s.identityUses[credPersonalPerson], s.identityUses[credPersonCookie]
	s.identityUsesMu.Unlock()
	if !token.at.Equal(untracked) || token.userAgent != "dispatch-cli" || token.route != "/api/v1/issues" {
		t.Fatalf("the personal token's last use = %+v, want the CLI request at %s", token, untracked)
	}
	if !cookie.at.Equal(untracked.Add(2 * time.Second)) {
		t.Fatalf("the cookie's last use = %+v, want the browser request", cookie)
	}
	own := identifierIdentityUse{at: tracked, method: http.MethodPost, route: "/api/v1/issues", userAgent: "d12-fresh-clean-b"}
	from, isUntracked := identifierIdentitySettleFrom(own, token)
	if !from.Equal(untracked) || !isUntracked {
		t.Fatalf("the settle runs from %s (untracked=%t), want the untracked request's end %s", from, isUntracked, untracked)
	}
	ownOnly, _ := identifierIdentitySettleFrom(own, identifierIdentityUse{})
	if next := ownOnly.Add(identifierIdentityCacheTTL); next.After(untracked.Add(identifierIdentityCacheTTL)) || !next.After(untracked) {
		t.Fatalf("must-fail control: the settle from the harness's own send alone ends at %s, which must fall inside the untracked request's cached answer (%s to %s)", next, untracked, untracked.Add(identifierIdentityCacheTTL))
	}
	t.Logf("must-fail control: the settle from the harness's own send alone ends at %s, inside the cached answer the CLI request left until %s", ownOnly.Add(identifierIdentityCacheTTL), untracked.Add(identifierIdentityCacheTTL))
	later := own
	later.at = untracked.Add(time.Second)
	if from, isUntracked := identifierIdentitySettleFrom(later, token); !from.Equal(later.at) || isUntracked {
		t.Fatalf("a later own send must stand: from %s untracked=%t", from, isUntracked)
	}
	ownLine := own
	ownLine.at = tracked.Add(time.Millisecond)
	if from, isUntracked := identifierIdentitySettleFrom(own, ownLine); !from.Equal(ownLine.at) || isUntracked {
		t.Fatalf("the own send's line, written after its answer, must lengthen the wait and name no other request: from %s untracked=%t", from, isUntracked)
	}
	if _, _, ok := identifierIdentityUseOf(`time=2026-12-23T13:16:50Z level=INFO msg="dispatch: request" caller_kind=token caller=bob@example.test`, idRefPersonEmail); ok {
		t.Fatal("another person's line must present nothing of the person's")
	}
}

// tokenLastUse is the last_used_at, as text, of the personal token a request presenting kind
// carries on s; nil for a credential that is no personal token, and for a token never used.
func (s *identifierRoleStack) tokenLastUse(t *testing.T, kind identifierCredentialKind) *string {
	t.Helper()
	secret := map[identifierCredentialKind]string{credPersonalPerson: s.Creds.PersonalPersonToken, credPersonalRead: s.Creds.PersonalReadToken, credPersonalSettings: s.Creds.PersonalSettingsToken}[kind]
	if secret == "" {
		return nil
	}
	sum := sha256.Sum256([]byte(secret))
	var used *string
	if err := s.Pool.QueryRow(context.Background(), `
		SELECT last_used_at::text FROM agent_tokens WHERE token_hash = $1
		UNION ALL
		SELECT last_used_at::text FROM agent_read_tokens WHERE token_hash = $1`, sum[:]).Scan(&used); err != nil {
		t.Fatalf("%s read the last use of its %s token: %v", s.Role, kind, err)
	}
	return used
}

// sentRequest is req as s sent it (sendBuiltWitnessed), for the inventory entry whose route pattern
// is pattern: the target's path and query as they went on the wire, the Content-Type the request
// went with (doHTTPRequestWithTE sends a body that names none as application/json), the body, the
// Idempotency-Key it went with (req.IdempotencyKey over a key its headers carry), whether its one
// Prefer line is exactly the recipients preference, the credential it was sent with, the tie of the
// broker token it presented (identifierPresentedBrokerToken), and the personal token its
// Authorization presented as s's database holds it (presentedToken). A request_keys row's
// request_digest is taken over all but the last five on the side that stored
// the row.
func (s *identifierRoleStack) sentRequest(req identifierBuiltRequest, pattern string) *identifierSentRequest {
	target, err := url.Parse(s.Process.url(req.Path))
	if err != nil {
		return nil
	}
	contentType := req.Headers.Get("Content-Type")
	if contentType == "" && req.Body != "" {
		contentType = "application/json"
	}
	var rigToken string
	if s.Rig != nil {
		rigToken = s.Rig.brokerPersonToken
	}
	return &identifierSentRequest{
		Method: req.Method, Pattern: pattern, Path: target.EscapedPath(), RawQuery: target.RawQuery,
		ContentType: contentType, Body: []byte(req.Body),
		IdempotencyKey: cmp.Or(req.IdempotencyKey, req.Headers.Get("Idempotency-Key")),
		Prefer:         slices.Equal(req.Headers.Values("Prefer"), []string{wbRecipientPreference}),
		Credential:     req.Credential,
		BrokerTie:      identifierBrokerTieOf(identifierPresentedBrokerToken(req, rigToken)),
		Token:          s.presentedToken(req),
	}
}

// readAroundExchange calls req's exchange hook on s at moment and keeps what it read on s under the
// hook's key. A read that failed is kept as failed and logged: the binder then finds no value and
// leaves the value it would bind unbound, a difference, rather than the read failing the case.
func (s *identifierRoleStack) readAroundExchange(t *testing.T, req identifierBuiltRequest, moment identifierExchangeMoment) {
	t.Helper()
	hook := req.ExchangeHook
	if hook.Read == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	value, err := hook.Read(ctx, identifierExchangePoint{Stack: s, Method: req.Method, Moment: moment})
	if err != nil {
		t.Logf("%s %s %s: the exchange hook's read %s the exchange failed: %v", s.Role, req.Method, req.Path, moment, err)
	}
	s.keepExchangeRead(hook.Key, identifierExchangeRead{Method: req.Method, Moment: moment, Value: value, Err: err})
}

func (s *identifierRoleStack) keepExchangeRead(key string, read identifierExchangeRead) {
	s.exchangeMu.Lock()
	defer s.exchangeMu.Unlock()
	if s.exchanges == nil {
		s.exchanges = map[string]identifierExchangeReads{}
	}
	s.exchanges[key] = append(s.exchanges[key], read)
}

// exchangeReads is each read the exchange hook keyed key made on s, in the order made: W's at
// warning-build on W's stack, which a W-to-B comparison finds on the same stack, B's and H's at
// refusal-build on theirs, and a HEAD's paired GET's after the HEAD's own. A case binder reads each
// side's from its own stack in AfterComparison:
//
//	l, lok := leftStack.exchangeReads(req.ExchangeHook.Key).value(http.MethodGet, identifierAfterExchange)
//	r, rok := rightStack.exchangeReads(req.ExchangeHook.Key).value(http.MethodGet, identifierAfterExchange)
func (s *identifierRoleStack) exchangeReads(key string) identifierExchangeReads {
	if s == nil {
		return nil
	}
	s.exchangeMu.Lock()
	defer s.exchangeMu.Unlock()
	return slices.Clone(s.exchanges[key])
}

// TestIdentifierExchangeReadsAnswerEachExchangesOwnRead holds what a case binder reads of the
// exchange hook's reads: each stack keeps its own under the case's key, and a binder finds the read
// of the exchange and moment it names, the last such read, and no value where that read failed or
// none was made.
func TestIdentifierExchangeReadsAnswerEachExchangesOwnRead(t *testing.T) {
	const key = "7"
	w, b := &identifierRoleStack{Role: "W"}, &identifierRoleStack{Role: "B"}
	for _, read := range []identifierExchangeRead{
		{Method: http.MethodHead, Moment: identifierBeforeExchange, Value: "w-head-before"},
		{Method: http.MethodHead, Moment: identifierAfterExchange, Value: "w-head-after"},
		{Method: http.MethodGet, Moment: identifierBeforeExchange, Value: "w-get-before"},
		{Method: http.MethodGet, Moment: identifierAfterExchange, Value: "w-get-after"},
	} {
		w.keepExchangeRead(key, read)
	}
	b.keepExchangeRead(key, identifierExchangeRead{Method: http.MethodGet, Moment: identifierAfterExchange, Value: "b-first"})
	b.keepExchangeRead(key, identifierExchangeRead{Method: http.MethodGet, Moment: identifierAfterExchange, Value: "b-last"})
	b.keepExchangeRead(key, identifierExchangeRead{Method: http.MethodHead, Moment: identifierAfterExchange, Err: errors.New("read failed")})
	for _, c := range []struct {
		name   string
		stack  *identifierRoleStack
		key    string
		method string
		moment identifierExchangeMoment
		want   any
		ok     bool
	}{
		{"a HEAD's own read after it", w, key, http.MethodHead, identifierAfterExchange, "w-head-after", true},
		{"its paired GET's read before it", w, key, http.MethodGet, identifierBeforeExchange, "w-get-before", true},
		{"its paired GET's read after it", w, key, http.MethodGet, identifierAfterExchange, "w-get-after", true},
		{"the other side's, on its own stack", b, key, http.MethodGet, identifierAfterExchange, "b-last", true},
		{"a read that failed", b, key, http.MethodHead, identifierAfterExchange, nil, false},
		{"an exchange the side made no read of", b, key, http.MethodGet, identifierBeforeExchange, nil, false},
		{"another case's key", w, "8", http.MethodGet, identifierAfterExchange, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got, ok := c.stack.exchangeReads(c.key).value(c.method, c.moment); got != c.want || ok != c.ok {
				t.Errorf("value=%v ok=%v, want %v ok=%v", got, ok, c.want, c.ok)
			}
		})
	}
}

func (s *identifierRoleStack) sendPairedGET(t *testing.T, label string, headReq identifierBuiltRequest, headAns httpAnswer, headWindow identifierTimeWindow) *identifierObservedAnswer {
	t.Helper()
	return s.sendPairedGETWitnessed(t, label, headReq, headAns, headWindow, nil)
}

// sendPairedGETWitnessed is sendPairedGET for a HEAD whose own generated clock values headClocks
// witnesses (sendBuiltWitnessed), which its Content-Length check binds against.
func (s *identifierRoleStack) sendPairedGETWitnessed(t *testing.T, label string, headReq identifierBuiltRequest, headAns httpAnswer, headWindow identifierTimeWindow, headClocks map[string]identifierClockValue) *identifierObservedAnswer {
	t.Helper()
	if !strings.EqualFold(headReq.Method, http.MethodHead) {
		return nil
	}
	if len(headAns.body) != 0 {
		t.Errorf("%s: HEAD response carried %d body bytes, want 0", label, len(headAns.body))
	}
	s.openWindow(t, label+" before paired GET")
	beforeGET := captureEffectSnapshot(t, context.Background(), s.Pool, s.Probes, headReq.ExtraTables)
	getReq := headReq
	getReq.inventoryEffects = nil
	getReq.Method = http.MethodGet
	if getReq.UserAgent != "" {
		getReq.UserAgent += "-paired-get"
	}
	getAns, getTE, getWin, _, getClocks := s.sendBuiltWitnessed(t, getReq)
	afterGET := captureEffectSnapshot(t, context.Background(), s.Pool, s.Probes, headReq.ExtraTables)
	assertReadSnapshotUnchanged(t, label+" (paired GET)", beforeGET, afterGET)

	if headAns.status != getAns.status {
		t.Errorf("%s: HEAD status=%d does not equal paired GET status=%d", label, headAns.status, getAns.status)
	}
	getObs := &identifierObservedAnswer{
		Method:           http.MethodGet,
		Status:           getAns.status,
		Header:           getAns.header,
		TransferEncoding: getTE,
		Body:             getAns.body,
		Window:           getWin,
		BuildCommit:      s.Health.Commit,
		BuiltCommit:      s.Input.DispatchCommit,
		Clocks:           getClocks,
	}
	headObs := identifierObservedAnswer{
		Method:                 http.MethodHead,
		Status:                 headAns.status,
		Header:                 headAns.header,
		Body:                   headAns.body,
		Window:                 headWindow,
		HeadVolatileTimestamps: headReq.HeadVolatileTimestamps,
		Clocks:                 headClocks,
	}
	diffs, bindings, _ := checkHEADContentLengthAgainstPairedGET(label, headObs, *getObs, identifierComparisonConfig{TimestampPaths: headReq.TimestampPaths})
	for _, d := range diffs {
		t.Errorf("%s", d)
	}
	for _, b := range bindings {
		t.Logf("%s: %s %s", label, b.Kind, b.Source)
	}
	return getObs
}

// assertReadSnapshotUnchanged requires every database table and write-effect probe to remain
// identical across a paired GET (read-only queries to listener/broker/GitHub are permitted).
func assertReadSnapshotUnchanged(t *testing.T, label string, before, after identifierEffectSnapshot) {
	t.Helper()
	diffs := identifierSnapshotTableDiffs(before, after, nil)
	diffs = append(diffs, identifierSnapshotProbeDiffs(before, after, map[string]bool{
		"listener_requests": true, "broker_relays": true, "github_requests": true,
	})...)
	if len(diffs) > 0 {
		t.Errorf("%s: paired GET caused unexpected side effects:\n  %s", label, strings.Join(diffs, "\n  "))
	}
}

func doHTTPRequest(t testing.TB, client *http.Client, method, target, host string, header http.Header, body string) httpAnswer {
	t.Helper()
	ans, _ := doHTTPRequestWithTE(t, client, method, target, host, header, body)
	return ans
}

func doHTTPRequestWithTE(t testing.TB, client *http.Client, method, target, host string, header http.Header, body string) (httpAnswer, []string) {
	t.Helper()
	identifierInventoryPhase(t, "")
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, target, r)
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, target, err)
	}
	if body != "" && header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, vals := range header {
		req.Header[k] = slices.Clone(vals)
	}
	if host != "" {
		req.Host = host
	}
	answered := identifierRecordPresentation(target, req.Header)
	resp, err := client.Do(req)
	if err != nil {
		if failure := identifierListenerCallFailure(t, method, target, err); failure != "" {
			t.Fatal(failure)
		}
		t.Fatalf("%s %s: %s", method, target, identifierCallError(err))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		if failure := identifierListenerCallFailure(t, method, target, err); failure != "" {
			t.Fatal(failure)
		}
		t.Fatalf("%s %s read body: %s", method, target, identifierCallError(err))
	}
	answered()
	return httpAnswer{status: resp.StatusCode, header: resp.Header, body: data}, slices.Clone(resp.TransferEncoding)
}

// countRequests counts, in s.inFlight, each request c sends until its answer's body is closed.
func (s *identifierRoleStack) countRequests(c *http.Client) {
	if s.inFlight == nil {
		s.inFlight = new(atomic.Int64)
	}
	next := c.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	c.Transport = identifierCountedTransport{next: next, inFlight: s.inFlight}
}

// identifierCountedTransport counts, in inFlight, each request it sends through next from its send
// until its answer's body is closed, or until the send fails.
type identifierCountedTransport struct {
	next     http.RoundTripper
	inFlight *atomic.Int64
}

func (c identifierCountedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.inFlight.Add(1)
	resp, err := c.next.RoundTrip(r)
	if err != nil {
		c.inFlight.Add(-1)
		return nil, err
	}
	resp.Body = &identifierCountedBody{ReadCloser: resp.Body, inFlight: c.inFlight}
	return resp, nil
}

// identifierCountedBody is an answer's body that ends its request's count once it is closed.
type identifierCountedBody struct {
	io.ReadCloser
	once     sync.Once
	inFlight *atomic.Int64
}

func (b *identifierCountedBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() { b.inFlight.Add(-1) })
	return err
}

// identifierDirectClient is the client the harness sends a process's requests on straight to its
// port, a stack's Dispatch and listener and the API host's alike: it follows no redirect, so a case
// reads each answer as sent, and it sends each request over a connection of its own
// (identifierOneConnectionEach). Dispatch answers a request on a connection past a set age with
// Connection: close, and a keyed write stores that header with the answer it keeps, so a request on
// a reused connection would store a header that says only how long the harness waited before it.
func identifierDirectClient() *http.Client {
	return &http.Client{
		Transport:     identifierOneConnectionEach{},
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// identifierOneConnectionEach sends each request over a connection of its own, closed once its
// answer's body is: a transport retries a request only on a connection it reused, and one that may
// not reuse connections writes Connection: close on each request instead.
type identifierOneConnectionEach struct{}

func (identifierOneConnectionEach) RoundTrip(r *http.Request) (*http.Response, error) {
	transport := &http.Transport{DisableCompression: true}
	resp, err := transport.RoundTrip(r)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, err
	}
	resp.Body = identifierClosingBody{ReadCloser: resp.Body, closed: transport.CloseIdleConnections}
	return resp, nil
}

// identifierClosingBody is an answer's body that calls closed once it is closed.
type identifierClosingBody struct {
	io.ReadCloser
	closed func()
}

func (b identifierClosingBody) Close() error {
	err := b.ReadCloser.Close()
	b.closed()
	return err
}

// TestIdentifierDirectClientSendsEachRequestOnAConnectionOfItsOwn holds identifierDirectClient to a
// new connection for each of two keyed requests, neither carrying a Connection header, so no request
// reaches Dispatch on a connection old enough to be answered Connection: close. A keep-alive client
// sends the same two requests on one connection, so the count tells reuse from none.
func TestIdentifierDirectClientSendsEachRequestOnAConnectionOfItsOwn(t *testing.T) {
	keepAlive := &http.Transport{DisableCompression: true}
	t.Cleanup(keepAlive.CloseIdleConnections)
	for _, c := range []struct {
		name        string
		client      *http.Client
		connections int64
	}{
		{"direct client", identifierDirectClient(), 2},
		{"keep-alive client", &http.Client{Transport: keepAlive, Timeout: 30 * time.Second}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			var opened atomic.Int64
			var mu sync.Mutex
			var connection []string
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				mu.Lock()
				connection = append(connection, r.Header.Values("Connection")...)
				mu.Unlock()
				_, _ = io.WriteString(w, "answered")
			}))
			server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateNew {
					opened.Add(1)
				}
			}
			server.Start()
			t.Cleanup(server.Close)
			for range 2 {
				req, err := http.NewRequest(http.MethodPost, server.URL+"/api/v2/issues", strings.NewReader(`{"title":"each"}`))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Idempotency-Key", "one-connection-each")
				resp, err := c.client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if err != nil || resp.StatusCode != http.StatusOK || string(body) != "answered" {
					t.Fatalf("status=%d body=%q err=%v, want 200 answered", resp.StatusCode, body, err)
				}
			}
			if got := opened.Load(); got != c.connections {
				t.Errorf("two requests opened %d connections, want %d", got, c.connections)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(connection) != 0 {
				t.Errorf("the requests carried Connection %q, want none", connection)
			}
		})
	}
}

func tailLines(text string, n int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) <= n {
		return text
	}
	return strings.Join(lines[len(lines)-n:], "\n")
}

type identifierRefusalsHarness struct {
	Inputs           identifierRefusalsInputs
	Inventory        identifierInventoryFile
	ByID             map[string]identifierInventoryEntry
	Rig              *identifierSharedRig
	Coverage         *identifierCoverageTracker
	topT             *testing.T
	stackMu          sync.Mutex
	WarningDB        string
	Warning          *identifierRoleStack
	warningSeeded    bool
	Base             *identifierRoleStack
	Head             *identifierRoleStack
	UpgradedDB       string
	Upgraded         *identifierRoleStack
	hookStacks       map[string]*identifierRoleStack
	warningReadPools map[string]*pgxpool.Pool
	baseOnDB         map[string]*identifierRoleStack
	warningMu        sync.Mutex
	warningAnswers   map[string]identifierObservedAnswer
	warningSources   map[string]*identifierRoleStack
	refusalForms     map[string]bool
	caseSeqs         map[string]int64
	caseCounter      atomic.Int64
	tokenKeysOnce    sync.Once
	tokenKeys        map[string]*rsa.PublicKey
	tokenKeysErr     error
	// upgradedReference is mixed-build's B-own database: a copy of UpgradedDB as W's seeding left
	// it (famMiscReference), "" where the run holds no mixed-build.
	upgradedReference string
}

func (h *identifierRefusalsHarness) nextUserAgent(prefix string) string {
	n := h.caseCounter.Add(1)
	return fmt.Sprintf("l3242-%s-%d", prefix, n)
}

// nextUserAgent names a request the stack sends as the harness names each request
// (identifierRefusalsHarness.nextUserAgent), so its access line is the only one that carries it
// (identifierAccessOf).
func (s *identifierRoleStack) nextUserAgent(prefix string) string {
	return s.Rig.nextUserAgent(prefix)
}

// caseSeq is the Seq every build of id/form is sent with: the first build takes it, warning-build's
// W where it runs, and refusal-build's H and B take the same one. Builders derive keys, names and
// bodies from Seq, so W, B and H are sent the same inputs, each on a database of its own.
func (h *identifierRefusalsHarness) caseSeq(id, form string) int64 {
	h.warningMu.Lock()
	defer h.warningMu.Unlock()
	if h.caseSeqs == nil {
		h.caseSeqs = map[string]int64{}
	}
	key := id + "/" + form
	seq, ok := h.caseSeqs[key]
	if !ok {
		seq = h.caseCounter.Add(1)
		h.caseSeqs[key] = seq
	}
	return seq
}

func (h *identifierRefusalsHarness) ownerT(fallback *testing.T) *testing.T {
	if h.topT != nil {
		return h.topT
	}
	return fallback
}

func (h *identifierRefusalsHarness) recordWarningAnswer(id, form string, obs identifierObservedAnswer) {
	h.warningMu.Lock()
	defer h.warningMu.Unlock()
	if h.warningAnswers == nil {
		h.warningAnswers = map[string]identifierObservedAnswer{}
	}
	h.warningAnswers[id+"/"+form] = obs
}

func (h *identifierRefusalsHarness) warningAnswer(id, form string) (identifierObservedAnswer, bool) {
	h.warningMu.Lock()
	defer h.warningMu.Unlock()
	obs, ok := h.warningAnswers[id+"/"+form]
	return obs, ok
}

// recordWarningSource keeps the W stack whose database holds id/form's W rows, which the
// refusal-build W-to-B comparison reads its source columns from.
func (h *identifierRefusalsHarness) recordWarningSource(id, form string, stack *identifierRoleStack) {
	h.warningMu.Lock()
	defer h.warningMu.Unlock()
	if h.warningSources == nil {
		h.warningSources = map[string]*identifierRoleStack{}
	}
	h.warningSources[id+"/"+form] = stack
}

func (h *identifierRefusalsHarness) markRefusalForm(id, form string) {
	h.warningMu.Lock()
	defer h.warningMu.Unlock()
	if h.refusalForms == nil {
		h.refusalForms = map[string]bool{}
	}
	h.refusalForms[id+"/"+form] = true
}

// warningOnlyForms lists the warning-build forms that no refusal-build case ran, so none has a
// W-to-B comparison.
func (h *identifierRefusalsHarness) warningOnlyForms() []string {
	h.warningMu.Lock()
	defer h.warningMu.Unlock()
	var only []string
	for key := range h.warningAnswers {
		if !h.refusalForms[key] {
			only = append(only, key)
		}
	}
	slices.Sort(only)
	return only
}

// releaseWarningEffects drops the request effects of W's stored answer for id/form once the form's
// refusal-build comparisons have read them.
func (h *identifierRefusalsHarness) releaseWarningEffects(id, form string) {
	h.warningMu.Lock()
	defer h.warningMu.Unlock()
	if obs, ok := h.warningAnswers[id+"/"+form]; ok {
		obs.RequestEffects = nil
		h.warningAnswers[id+"/"+form] = obs
	}
}

// identifierMissingWarningAnswer is the verdict on a comparison of mode whose form warning-build
// stored no W answer for: outside collect mode the case fails, naming the comparison (failure); in
// collect mode it is recorded not compared for reason, which the union of a collect census fails
// (identifierCollectFailingReasons), in every mode, so a production case whose one comparison is
// W-to-P keeps no no-b-in-mode reason for a form it never compared.
func identifierMissingWarningAnswer(mode identifierComparisonMode, id, form string, collect bool) (failure, reason string) {
	if collect {
		return "", "w-answer-not-observed"
	}
	roles := identifierModeRoles[mode]
	return fmt.Sprintf("%s (%s): warning-build stored no W answer, so its %s-to-%s comparison cannot run", id, form, roles[0], roles[1]), ""
}

// identifierMissingAnswerT is the part of *testing.T the step for a missing W answer reads.
type identifierMissingAnswerT interface {
	identifierInventoryT
	Error(args ...any)
	Helper()
}

// identifierRecordMissingWarningAnswer is compareWarningAnswer's step for a comparison of mode
// whose form warning-build stored no W answer for: with no inventory (inv nil) it fails the case
// by identifierMissingWarningAnswer's failure; with one it records the case not compared for that
// verdict's reason, over any reason the case named before.
func identifierRecordMissingWarningAnswer(t identifierMissingAnswerT, inv *identifierDifferenceInventory, mode identifierComparisonMode, id, form string) {
	t.Helper()
	failure, reason := identifierMissingWarningAnswer(mode, id, form, inv != nil)
	if failure != "" {
		t.Error(failure)
		return
	}
	identifierPrivateAnswersBind(t)
	inv.markNotCompared(inv.bind(t, ""), reason, "warning-build stored no W answer for this form")
}

// missingAnswerT is a case's fakeInventoryT that keeps each error it is given.
type missingAnswerT struct {
	*fakeInventoryT
	errors []string
}

func (m *missingAnswerT) Error(args ...any) { m.errors = append(m.errors, fmt.Sprint(args...)) }

func (m *missingAnswerT) Helper() {}

// TestIdentifierRefusalsMissingWarningAnswer holds a form warning-build stored no W answer for to
// its verdict (identifierMissingWarningAnswer) in W-to-B and in W-to-H, and, over a real inventory,
// compareWarningAnswer's step for it (identifierRecordMissingWarningAnswer) to the case record it
// leaves: not compared for w-answer-not-observed in a production case that named no-b-in-mode
// before its W-to-P comparison, in a complete-mode form compared with B alone, and in one compared
// with B and with H. It runs no stack.
func TestIdentifierRefusalsMissingWarningAnswer(t *testing.T) {
	const id, form = "r01-post-api-v1-things-title", "lf"
	for _, mode := range []identifierComparisonMode{compareWToB, compareWToH} {
		roles := identifierModeRoles[mode]
		want := fmt.Sprintf("%s (%s): warning-build stored no W answer, so its %s-to-%s comparison cannot run", id, form, roles[0], roles[1])
		if failure, reason := identifierMissingWarningAnswer(mode, id, form, false); failure != want || reason != "" {
			t.Errorf("outside collect mode a %s comparison with no W answer fails with %q and records %q, want the failure %q and no reason", mode, failure, reason, want)
		}
		if failure, reason := identifierMissingWarningAnswer(mode, id, form, true); failure != "" || reason != "w-answer-not-observed" {
			t.Errorf("in collect mode a %s comparison with no W answer fails with %q and records reason %q, want no failure and w-answer-not-observed", mode, failure, reason)
		}
		outside := &missingAnswerT{fakeInventoryT: &fakeInventoryT{name: "TestIdentifierRefusalsLive/refusal-build/" + id + "/" + form}}
		identifierRecordMissingWarningAnswer(outside, nil, mode, id, form)
		if !slices.Equal(outside.errors, []string{want}) {
			t.Errorf("with no inventory the step for a %s comparison with no W answer fails the case with %q, want %q", mode, outside.errors, want)
		}
	}

	dir := t.TempDir()
	inv, err := newIdentifierDifferenceInventory(dir)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name       string
		production bool
		modes      []identifierComparisonMode
	}{
		{"production W-to-P", true, []identifierComparisonMode{compareWToH}},
		{"complete control form", false, []identifierComparisonMode{compareWToB}},
		{"complete ordinary form", false, []identifierComparisonMode{compareWToB, compareWToH}},
	}
	ids := map[string]string{}
	for _, c := range cases {
		f := &missingAnswerT{fakeInventoryT: &fakeInventoryT{name: "TestIdentifierRefusalsLive/refusal-build/" + id + "/" + c.name}}
		ids[c.name] = f.name
		if c.production {
			inv.markNotCompared(inv.bind(f, ""), "no-b-in-mode", "production mode runs no B")
		}
		for _, mode := range c.modes {
			identifierRecordMissingWarningAnswer(f, inv, mode, id, form)
		}
		if len(f.errors) != 0 {
			t.Errorf("%s: in collect mode the step fails the case with %q", c.name, f.errors)
		}
		f.end()
	}
	if _, err := inv.writeSummary(nil); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, idRefInventoryCasesFile))
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]identifierInventoryCaseRecord{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		var rec identifierInventoryCaseRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		byID[rec.CaseID] = rec
	}
	for _, c := range cases {
		if rec := byID[ids[c.name]]; rec.Status != "not-compared" || rec.Reason != "w-answer-not-observed" || rec.Detail != "warning-build stored no W answer for this form" {
			t.Errorf("%s: a form warning-build stored no W answer for leaves the case record %q for %q (%q), want not-compared for w-answer-not-observed", c.name, rec.Status, rec.Reason, rec.Detail)
		}
	}
}

// compareWarningAnswer compares the W answer warning-build stored for id/form with right, the
// answer B (compareWToB) or the head role (compareWToH) gave req, the same form's request on that
// side, under the compatibility list's entries for the case (identifierWToBRulesFor) and, W-to-H,
// the case's R4 permissions: H incorporates B's main, so W may differ from either only as the list
// and R4 allow, and production mode compares W with P by the same rules
// (identifierRefusalBuildComparesWToHead).
// Outside collect mode each difference fails the case, and so does a form warning-build
// stored no W answer for; in collect mode, which gathers the differences the list does not yet
// name, the comparison is recorded alone (identifierWarningComparisonFailure), and a form with no
// W answer is recorded not compared (identifierRecordMissingWarningAnswer). The binder runs on
// W's stack and the right side's, W on the left: the builder's W-to-H binder where it has one, and
// otherwise its own binder under a soft handle, so a check of it that fails, or a database read
// that fails, leaves a value unbound, a difference, rather than failing the case by itself.
func (h *identifierRefusalsHarness) compareWarningAnswer(t *testing.T, mode identifierComparisonMode, id, form string, req identifierBuiltRequest, right identifierObservedAnswer, rightStack *identifierRoleStack) {
	t.Helper()
	inv, _ := identifierInventoryGlobal()
	collect := inv != nil
	roles := identifierModeRoles[mode]
	wObs, ok := h.warningAnswer(id, form)
	if !ok {
		identifierRecordMissingWarningAnswer(t, inv, mode, id, form)
		return
	}
	right.RequestEffects = req.inventoryEffects
	h.warningMu.Lock()
	recorded := h.warningSources[id+"/"+form]
	h.warningMu.Unlock()
	wStack, wErr := h.sourceStack(t, recorded)
	if wErr != nil {
		t.Logf("%s-to-%s %s/%s reads no W row: %v", roles[0], roles[1], id, form, wErr)
	}

	built := req
	built.IDPaths = maps.Clone(req.IDPaths)
	if built.IDPaths == nil {
		built.IDPaths = map[string]string{}
	}
	built.TimestampPaths = maps.Clone(req.TimestampPaths)
	if built.TimestampPaths == nil {
		built.TimestampPaths = map[string]identifierTimestampBinding{}
	}
	binder := newIdentifierIDBinder()
	if wErr == nil && rightStack != nil && rightStack.Pool != nil {
		wAns := httpAnswer{status: wObs.Status, header: wObs.Header, body: wObs.Body}
		rAns := httpAnswer{status: right.Status, header: right.Header, body: right.Body}
		switch {
		case mode == compareWToH && req.AfterWToHComparison != nil:
			cbW, cbH := wObs, right
			if wObs.PairedGET != nil && right.PairedGET != nil {
				cbW, cbH = *wObs.PairedGET, *right.PairedGET
			}
			req.AfterWToHComparison(t, &built, wStack, rightStack, cbW, cbH, binder)
		case req.AfterComparison != nil:
			cbW, cbR := wAns, rAns
			if wObs.PairedGET != nil && right.PairedGET != nil {
				cbW = httpAnswer{status: wObs.PairedGET.Status, header: wObs.PairedGET.Header, body: wObs.PairedGET.Body}
				cbR = httpAnswer{status: right.PairedGET.Status, header: right.PairedGET.Header, body: right.PairedGET.Body}
			}
			if failed := identifierRunSoftly(t, func(tb testing.TB) {
				req.AfterComparison(tb, &built, wStack, rightStack, cbW, cbR, binder)
			}); failed > 0 {
				t.Logf("%s-to-%s binder of %s/%s: %d checks failed, so the values they bind stay unbound", roles[0], roles[1], id, form, failed)
			}
		}
		bindWriteRecipientRows(&built, wStack, rightStack, wAns, rAns, wObs.Window, right.Window, binder)
		bindFixtureTokenRows(t, wStack, rightStack, binder)
	}
	stored := func(side, source string, value any) bool {
		table, expr, ok := identifierWToBSourceQuery(source)
		if !ok || rightStack == nil {
			return false
		}
		pool := rightStack.Pool
		if side == "W" {
			if wErr != nil {
				return false
			}
			pool = wStack.Pool
		}
		if pool == nil {
			return false
		}
		query, arg := fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s WHERE (%s)::text = $1)`, table, expr), any(fmt.Sprint(value))
		if tv, isTime := value.(time.Time); isTime {
			query, arg = fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s WHERE (%s)::timestamptz = $1)`, table, expr), tv
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var found bool
		return pool.QueryRow(ctx, query, arg).Scan(&found) == nil && found
	}
	base := identifierInboxCountsFixture(t, right, rightStack)
	base.RewriteRun = req.RewriteRun
	if wTexts, rTexts := identifierBoundExchangeRead[[]string](wStack, &built), identifierBoundExchangeRead[[]string](rightStack, &built); wTexts != nil && rTexts != nil {
		base.ModelTexts = &[2][]string{wTexts, rTexts}
	}
	fixture, err := identifierRefusalBuildFixture(mode, right, req.RecipientSeeds, base)
	if err != nil {
		t.Errorf("%s (%s): WB-1's prediction: %v", id, form, err)
	}
	res := identifierWarningComparison(mode, id+"/"+form, wObs, right, req, built, identifierRequestLoneCRValues(req, h.ByID), fixture, binder, stored, h.effectConfig(t, req))
	if failure := identifierWarningComparisonFailure(res, collect); failure != "" {
		t.Errorf("%s (%s) %s", id, form, failure)
	}
}

// identifierWarningComparison is the comparison compareWarningAnswer makes of case caseID once the
// case's binder has run: W's stored answer with right, req's answer on the other side, under the
// compatibility list's entries for the case, which the comparison asks the registry for
// (identifierWToBRulesFor), and, W-to-H, req's R4 permissions. built holds req's paths with those
// the binder declared; loneCR is each identifier value of req that holds a lone CR
// (identifierRequestLoneCRValues), which no entry permits H or P to differ by; fixture is what the
// case's stored rows give its new read routes (identifierInboxCountsFixture), and, for a write
// refusal-build compares W-to-B, its route class's prediction of B's recipients
// (identifierRefusalBuildFixture).
func identifierWarningComparison(mode identifierComparisonMode, caseID string, wObs, right identifierObservedAnswer, req, built identifierBuiltRequest, loneCR []string, fixture identifierWToBFixture, binder *identifierIDBinder, stored identifierWToBSourceCheck, effects identifierEffectConfig) identifierComparisonResult {
	in := identifierRefusalBuildWToB{
		Mode: mode, Binder: binder, IDPaths: built.IDPaths, TimestampPaths: built.TimestampPaths, DeriveETag: built.DeriveETag, Stored: stored,
		WToB:    &identifierWToBCase{CaseID: caseID, Request: identifierRefusalBuildWToBRequest(req, right.Sent, loneCR), Fixture: fixture},
		Effects: effects,
	}
	if mode == compareWToH {
		in.R4Permissions = req.R4Permissions
	}
	return compareIdentifierAnswers(wObs, right, identifierRefusalBuildWToBConfig(wObs, right, in))
}

// identifierRefusalBuildWToBRequest is req as the compatibility list's entries read it: what the
// side sent for it (sent, identifierRoleStack.sentRequest), the session its credential proves, and
// loneCR, its identifier values that hold a lone CR. Refusal-build sends each form once on each
// build, each build on a database of its own, so a keyed form's key is fresh on both sides.
func identifierRefusalBuildWToBRequest(req identifierBuiltRequest, sent *identifierSentRequest, loneCR []string) identifierWToBRequest {
	out := identifierWToBRequest{Method: req.Method, Credential: req.Credential}
	if sent != nil {
		out = identifierWToBRequestOf(sent)
	}
	out.ProvedSession, out.LoneCRValues = r4CredentialSession(out.Credential), loneCR
	if out.IdempotencyKey != "" {
		out.Replay, out.KeyOrigin = wtobReplayFresh, wtobReplayFresh
	}
	return out
}

// identifierRequestLoneCRValues is each value req sends in an identifier slot of its route that
// holds a lone CR, a CR no LF follows: a slot is a field entries, the identifier inventory, names
// for the route, read from the request's own path, query and body as the server decodes them
// (identifierSlotValues). Free text is in no slot.
func identifierRequestLoneCRValues(req identifierBuiltRequest, entries map[string]identifierInventoryEntry) []string {
	var out []string
	for value := range identifierSlotValues(req, entries) {
		if r4StringHoldsLoneCR(value) {
			out = append(out, value)
		}
	}
	slices.Sort(out)
	return out
}

// identifierInboxRow is one ask as GET /api/v1/inbox lists it: the members the count routes'
// rules read (api/inbox_counts.go, whose inboxCountRow takes the Inbox's JSON names) and its id.
type identifierInboxRow struct {
	ID     string `json:"id"`
	Author struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"author"`
	IssueKey     *string    `json:"issue_key"`
	WaitingOn    string     `json:"waiting_on"`
	SnoozedUntil *time.Time `json:"snoozed_until"`
}

// identifierInboxCounts is what the count routes answer from the asks the Inbox lists: all, every
// listed ask, and mine, the ones that wait on the caller's person (the ?assignee=me listing). An ask
// waits on the caller where it is the caller's, its turn is the human's and the caller's snooze, if
// any, is not past now. bySession has one entry per session that wrote a listed ask, sorted by
// session_id, with its asks waiting on the caller, its asks whose turn is the agent's and the
// distinct keys of their issues, ascending; waiting is the caller's asks waiting on the caller.
func identifierInboxCounts(all, mine []identifierInboxRow, now time.Time) (bySession []map[string]any, waiting int64) {
	waitsOnCaller := map[string]bool{}
	for _, ask := range mine {
		if ask.WaitingOn == "human" && (ask.SnoozedUntil == nil || !ask.SnoozedUntil.After(now)) {
			waitsOnCaller[ask.ID] = true
			waiting++
		}
	}
	type tally struct {
		onYou, onAgent int
		issues         []string
	}
	sessions := map[string]*tally{}
	for _, ask := range all {
		if ask.Author.Kind != "session" {
			continue
		}
		entry := sessions[ask.Author.ID]
		if entry == nil {
			entry = &tally{issues: []string{}}
			sessions[ask.Author.ID] = entry
		}
		if waitsOnCaller[ask.ID] {
			entry.onYou++
		}
		if ask.WaitingOn == "agent" {
			entry.onAgent++
		}
		if ask.IssueKey != nil {
			entry.issues = append(entry.issues, *ask.IssueKey)
		}
	}
	bySession = []map[string]any{}
	for _, id := range slices.Sorted(maps.Keys(sessions)) {
		entry := sessions[id]
		slices.Sort(entry.issues)
		bySession = append(bySession, map[string]any{
			"session_id": id, "waiting_on_you": entry.onYou, "waiting_on_agent": entry.onAgent, "issue_keys": slices.Compact(entry.issues),
		})
	}
	return bySession, waiting
}

// identifierInboxCountsFixture is the fixture of a refusal-build read of a count route s answered
// 200 (or a HEAD whose paired GET it answered 200): me/asks/by-session's sessions, or a waiting
// count, as the asks and snoozes stored in s's database give them through the Inbox's filters.
// Those are s's own Inbox listing as the same person, read right after the answer, every listed ask
// and the person's own, within the path's project for a project's count, counted by the rules the
// count routes share with the Inbox (identifierInboxCounts). A request's window holds no asks it
// did not change, so no snapshot gives them. Any other read has no such fixture.
func identifierInboxCountsFixture(t *testing.T, right identifierObservedAnswer, s *identifierRoleStack) identifierWToBFixture {
	t.Helper()
	answered := right
	if right.Method == http.MethodHead && right.PairedGET != nil {
		answered = *right.PairedGET
	}
	if s == nil || right.Sent == nil || answered.Status != http.StatusOK {
		return identifierWToBFixture{}
	}
	query := url.Values{}
	switch pattern := right.Sent.Pattern; {
	case strings.HasSuffix(pattern, "/me/asks/by-session"), strings.HasSuffix(pattern, "/me/asks/waiting-count"):
	case strings.HasSuffix(pattern, "/projects/{key}/asks/waiting-count"):
		parts := strings.Split(right.Sent.Path, "/")
		project, err := url.PathUnescape(parts[len(parts)-3])
		if err != nil {
			t.Errorf("%s read the project key of %s: %v", s.Role, right.Sent.Path, err)
			return identifierWToBFixture{}
		}
		query.Set("project", project)
	default:
		return identifierWToBFixture{}
	}
	list := func(assignee string) []identifierInboxRow {
		listing := maps.Clone(query)
		if assignee != "" {
			listing.Set("assignee", assignee)
		}
		path := "/api/v1/inbox?" + listing.Encode()
		ans := doHTTPRequest(t, s.DirectHTTP, http.MethodGet, s.Process.url(path), idRefCanonicalHost, s.credentialHeaders(t, credPersonalPerson, http.MethodGet, path), "")
		var rows []identifierInboxRow
		if ans.status != http.StatusOK || json.Unmarshal(ans.body, &rows) != nil {
			t.Errorf("%s Inbox listing %s: status=%d", s.Role, path, ans.status)
		}
		return rows
	}
	bySession, waiting := identifierInboxCounts(list(""), list("me"), time.Now())
	if strings.HasSuffix(right.Sent.Pattern, "/by-session") {
		return identifierWToBFixture{AsksBySession: bySession}
	}
	return identifierWToBFixture{WaitingCount: &waiting}
}

// identifierRefusalBuildComparesWToHead reports whether refusal-build compares W's stored answer to
// a form of class with the head role's answer in mode: with H's in complete mode, and with P's in
// production mode, which runs no B, by the same rules (compareWarningAnswer, compareWToH). The head
// refuses a control or answered-by form, and that refusal is held to the approved one instead.
func identifierRefusalBuildComparesWToHead(mode string, class identifierFormClass) bool {
	if mode != idRefModeComplete && mode != idRefModeProduction {
		return false
	}
	switch class {
	case formClassCompat, formClassOrdinary, formClassLineEndings:
		return true
	}
	return false
}

// TestIdentifierProductionComparesWWithP holds production mode's refusal-build to a W-to-P
// comparison of every form P does not refuse, and that comparison to failing on a difference no
// list entry or R4 permission names, while the same difference passes where the case's R4
// permission names it.
func TestIdentifierProductionComparesWWithP(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		mode  string
		class identifierFormClass
		want  bool
	}{
		{idRefModeProduction, formClassCompat, true},
		{idRefModeProduction, formClassOrdinary, true},
		{idRefModeProduction, formClassLineEndings, true},
		{idRefModeProduction, formClassControl, false},
		{idRefModeProduction, formClassAnsweredBy, false},
		{idRefModeComplete, formClassOrdinary, true},
		{idRefModeWarningOnly, formClassOrdinary, false},
	} {
		if got := identifierRefusalBuildComparesWToHead(c.mode, c.class); got != c.want {
			t.Errorf("mode %s class %s: refusal-build compares W with the head role=%t, want %t", c.mode, c.class, got, c.want)
		}
	}
	start := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	answer := func(at time.Duration, body string) identifierObservedAnswer {
		return identifierObservedAnswer{Method: http.MethodPatch, Status: http.StatusOK, Header: http.Header{}, Body: []byte(body),
			Window: identifierTimeWindow{Start: start.Add(at), End: start.Add(at + 2*time.Second)}}
	}
	w, p := answer(0, `{"title":"a\rb"}`+"\n"), answer(time.Minute, `{"title":"a\nb"}`+"\n")
	failure := func(req identifierBuiltRequest) string {
		res := identifierWarningComparison(compareWToH, "control", w, p, req, req, nil, identifierWToBFixture{}, newIdentifierIDBinder(), nil, identifierEffectConfig{})
		return identifierWarningComparisonFailure(res, false)
	}
	req := identifierBuiltRequest{Method: http.MethodPatch, Path: "/api/v1/issues/K-1"}
	if failure(req) == "" {
		t.Fatal("a W-to-P difference no list entry or R4 permission names must fail")
	}
	req.R4Permissions = []identifierR4Permission{{RuleID: "R4/lone-cr-as-lf", Path: "$.title", Check: func(l, r any) error {
		if ls, _ := l.(string); r4StringLoneCRToLF(ls) == r {
			return nil
		}
		return fmt.Errorf("P's value is not W's with each lone CR written as LF")
	}}}
	if got := failure(req); got != "" {
		t.Fatalf("the same difference the case's R4 permission names must pass: %s", got)
	}
}

// TestIdentifierInboxCountsFollowTheInboxRules holds the asks-count fixture to the count routes'
// rules over the Inbox's listed asks: an ask waits on the caller only where the caller's own
// listing holds it, its turn is the human's and its snooze is not past now (a snooze ending now
// counts); every session that wrote a listed ask has an entry, sorted by session id, even with
// nothing to count; a person's ask counts toward the waiting count but has no session entry; and
// a session's issue keys are distinct and ascending, an ask on no issue naming none.
func TestIdentifierInboxCountsFollowTheInboxRules(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	ask := func(id, kind, author, turn string, issue string, snoozed *time.Time) identifierInboxRow {
		row := identifierInboxRow{ID: id, WaitingOn: turn, SnoozedUntil: snoozed}
		row.Author.Kind, row.Author.ID = kind, author
		if issue != "" {
			row.IssueKey = &issue
		}
		return row
	}
	later, endsNow := now.Add(time.Hour), now
	all := []identifierInboxRow{
		ask("a1", "session", "s-b", "human", "K-2", nil),
		ask("a2", "session", "s-b", "human", "K-1", &later),
		ask("a3", "session", "s-b", "agent", "K-2", nil),
		ask("a4", "session", "s-a", "human", "", &endsNow),
		ask("a5", "session", "s-c", "human", "K-3", nil),
		ask("a6", "person", "ada", "human", "K-4", nil),
	}
	mine := []identifierInboxRow{all[0], all[1], all[3], all[5]}
	bySession, waiting := identifierInboxCounts(all, mine, now)
	want := []map[string]any{
		{"session_id": "s-a", "waiting_on_you": 1, "waiting_on_agent": 0, "issue_keys": []string{}},
		{"session_id": "s-b", "waiting_on_you": 1, "waiting_on_agent": 1, "issue_keys": []string{"K-1", "K-2"}},
		{"session_id": "s-c", "waiting_on_you": 0, "waiting_on_agent": 0, "issue_keys": []string{"K-3"}},
	}
	if !reflect.DeepEqual(bySession, want) {
		t.Errorf("sessions = %v, want %v", bySession, want)
	}
	if waiting != 3 {
		t.Errorf("waiting count = %d, want 3: the caller's unsnoozed human-turn asks, the person's own among them", waiting)
	}
}

// TestIdentifierRefusalBuildListRequest holds the request refusal-build gives the compatibility
// list's entries to what the side sent: its key, whether its one Prefer line is exactly the
// recipients preference, its credential and the session that proves, the key's origin, and each
// identifier value it carries that holds a lone CR, decoded, while free text and a CRLF are none.
func TestIdentifierRefusalBuildListRequest(t *testing.T) {
	t.Parallel()
	stack := &identifierRoleStack{Process: &dispatchProcess{port: 1}}
	headers := func(kv ...string) http.Header {
		h := http.Header{}
		for i := 0; i+1 < len(kv); i += 2 {
			h.Add(kv[i], kv[i+1])
		}
		return h
	}
	for _, c := range []struct {
		name       string
		req        identifierBuiltRequest
		key        string
		prefer     bool
		replay     identifierWToBReplay
		credential identifierCredentialKind
		proved     string
	}{
		{name: "unkeyed", req: identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues?x=1", Credential: credPersonalPerson},
			replay: wtobReplayNone, credential: credPersonalPerson},
		{name: "keyed-preferred", req: identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues", IdempotencyKey: "k-1",
			Credential: credSharedAgent, Headers: headers("Prefer", wbRecipientPreference)},
			key: "k-1", prefer: true, replay: wtobReplayFresh, credential: credSharedAgent, proved: idRefSharedAgentSess},
		{name: "header-key", req: identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues", Headers: headers("Idempotency-Key", "k-2")},
			key: "k-2", replay: wtobReplayFresh},
		{name: "field-key-over-header", req: identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues", IdempotencyKey: "k-3",
			Headers: headers("Idempotency-Key", "k-other"), Credential: credBrokerPerson},
			key: "k-3", replay: wtobReplayFresh, credential: credBrokerPerson, proved: idRefBrokerSession},
		{name: "other-preference", req: identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues", Headers: headers("Prefer", "return=minimal")},
			replay: wtobReplayNone},
		{name: "two-prefer-lines", req: identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues",
			Headers: headers("Prefer", wbRecipientPreference, "Prefer", "return=minimal")},
			replay: wtobReplayNone},
	} {
		sent := stack.sentRequest(c.req, "/api/v1/issues")
		if sent.IdempotencyKey != c.key || sent.Prefer != c.prefer || sent.Credential != c.credential {
			t.Errorf("%s: sent key=%q prefer=%t credential=%q, want %q %t %q", c.name, sent.IdempotencyKey, sent.Prefer, sent.Credential, c.key, c.prefer, c.credential)
		}
		got := identifierRefusalBuildWToBRequest(c.req, sent, []string{"lone\r"})
		if got.IdempotencyKey != c.key || got.Prefer != c.prefer || got.Credential != c.credential || got.ProvedSession != c.proved ||
			got.Replay != c.replay || got.KeyOrigin != c.replay || got.Pattern != "/api/v1/issues" || got.Path != "/api/v1/issues" ||
			!slices.Equal(got.LoneCRValues, []string{"lone\r"}) {
			t.Errorf("%s: the list's request is %+v", c.name, got)
		}
	}
	if got := identifierRefusalBuildWToBRequest(identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues?x=1", Body: "{}"},
		stack.sentRequest(identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues?x=1", Body: "{}"}, "/api/v1/issues"), nil); got.RawQuery != "x=1" || string(got.Body) != "{}" || got.Method != http.MethodPost {
		t.Errorf("the list's request does not carry the sent query and body: %+v", got)
	}

	entries := map[string]identifierInventoryEntry{
		"query":  {ID: "query", Method: http.MethodPost, Pattern: "/api/v1/agents/{session_id}/things", Field: "?session"},
		"path":   {ID: "path", Method: http.MethodPost, Pattern: "/api/v1/agents/{session_id}/things", Field: "path:session_id"},
		"actor":  {ID: "actor", Method: http.MethodPost, Pattern: "/api/v1/agents/{session_id}/things", Field: "actor.id"},
		"labels": {ID: "labels", Method: http.MethodPost, Pattern: "/api/v1/agents/{session_id}/things", Field: "labels[]"},
	}
	req := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/agents/s%0Dt/things?session=a%0Db",
		Body: `{"actor":{"kind":"session","id":"x\ry"},"labels":["crlf\r\n","lone\r"],"title":"free\rtext"}`}
	if got, want := identifierRequestLoneCRValues(req, entries), []string{"a\rb", "lone\r", "s\rt", "x\ry"}; !slices.Equal(got, want) {
		t.Errorf("lone-CR identifier values = %q, want %q", got, want)
	}
	clean := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/agents/s/things?session=a%0D%0Ab", Body: `{"title":"free\rtext"}`}
	if got := identifierRequestLoneCRValues(clean, entries); len(got) != 0 {
		t.Errorf("a request whose only lone CR is free text and whose identifiers hold a CRLF holds no lone-CR identifier, got %q", got)
	}
}

// TestIdentifierSentRequestNamesItsBrokerTokensTie holds a sent request's BrokerTie, which WB-57
// reads, to the broker token the request went with: an approval form's DPoP token in its own
// headers over its fresh token over the rig's token of a broker credential, each the tie the stub
// broker's answer for that token writes. An Authorization of another scheme, a credential that is
// no broker token, a stack with no rig and a token the broker does not answer present none.
func TestIdentifierSentRequestNamesItsBrokerTokensTie(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	const rigToken, freshToken, approveToken = "tie-sent-rig-token", "tie-sent-fresh-token", "tie-sent-approve-token"
	for token, session := range map[string]string{rigToken: "tie-sent-rig", freshToken: "tie-sent-fresh", approveToken: "tie-sent-approve"} {
		identifierBrokerSays(broker, token, ciphertoken.Introspection{Active: true, Session: session, Person: "Tie.Person@Example.com"})
	}
	stack := &identifierRoleStack{Process: &dispatchProcess{port: 1}, Rig: &identifierSharedRig{brokerPersonToken: rigToken}}
	approval := http.Header{"Authorization": {"DPoP " + approveToken}, "Dpop": {"proof"}}
	for _, c := range []struct {
		name    string
		stack   *identifierRoleStack
		req     identifierBuiltRequest
		session string
	}{
		{"the rig's token", stack, identifierBuiltRequest{Credential: credBrokerPerson}, "tie-sent-rig"},
		{"a fresh token", stack, identifierBuiltRequest{Credential: credBrokerPerson, FreshBrokerToken: freshToken}, "tie-sent-fresh"},
		{"an approval form's own token", stack, identifierBuiltRequest{Credential: credUnauthenticated, Headers: approval}, "tie-sent-approve"},
		{"a bearer token over a broker credential", stack, identifierBuiltRequest{Credential: credBrokerPerson, Headers: http.Header{"Authorization": {"Bearer " + rigToken}}}, ""},
		{"a personal token", stack, identifierBuiltRequest{Credential: credPersonalPerson}, ""},
		{"no rig", &identifierRoleStack{Process: &dispatchProcess{port: 1}}, identifierBuiltRequest{Credential: credBrokerPerson}, ""},
		{"a token the broker does not answer", stack, identifierBuiltRequest{Headers: http.Header{"Authorization": {"DPoP tie-sent-unknown"}, "Dpop": {"proof"}}}, ""},
	} {
		c.req.Method, c.req.Path = http.MethodPost, "/api/v1/issues"
		sent := c.stack.sentRequest(c.req, "/api/v1/issues")
		if sent.BrokerTie.Session != c.session || (c.session != "") != (sent.BrokerTie.Login != "") {
			t.Errorf("%s: the sent request's tie is %+v, want session %q with the token's person", c.name, sent.BrokerTie, c.session)
		}
		if got := identifierRefusalBuildWToBRequest(c.req, sent, nil); got.BrokerTie != sent.BrokerTie {
			t.Errorf("%s: the list's request names the tie %+v, want the sent request's %+v", c.name, got.BrokerTie, sent.BrokerTie)
		}
	}
}

// identifierRefusalBuildBToH is refusal-build's B-to-H comparison of a form: B's answer to baseReq
// with H's answer to req, each with the request effects its own request's capture collected, bound
// by the case's binder, req's declared paths and the case's R4 permissions, and by no compatibility
// rule, since H incorporates B's main.
func identifierRefusalBuildBToH(baseObs, headObs identifierObservedAnswer, baseReq, req identifierBuiltRequest, binder *identifierIDBinder, effects identifierEffectConfig) identifierComparisonResult {
	baseObs.RequestEffects, headObs.RequestEffects = baseReq.inventoryEffects, req.inventoryEffects
	return compareIdentifierAnswers(baseObs, headObs, identifierComparisonConfig{
		Mode: compareBToH, IDBinder: binder, IDPaths: req.IDPaths, TimestampPaths: req.TimestampPaths,
		R4Permissions: req.R4Permissions, DeriveETag: req.DeriveETag, Effects: effects,
	})
}

// TestIdentifierRefusalBuildBToHComparesEachSidesEffects holds refusal-build's B-to-H comparison to
// the request effects each side's own capture collected: B's and H's equal answers compare equal
// while their effects agree, and fail, naming the row or the call, where the effects differ in one
// changed row, one listener call or one session graph node H's window added and B's did not.
func TestIdentifierRefusalBuildBToHComparesEachSidesEffects(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	baseWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	headWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	sent := func(win identifierTimeWindow, title, interest string) identifierBuiltRequest {
		return identifierBuiltRequest{Method: http.MethodPatch, Path: "/api/v1/issues/K-1", inventoryEffects: &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"issues": {{Key: "key=K-1", Columns: map[string]any{
				"operation": "changed",
				"before":    map[string]any{"key": "K-1", "title": "Before"},
				"after":     map[string]any{"key": "K-1", "title": title},
			}}}, "graph_nodes": {}},
			Probes: map[string]int64{},
			Calls: map[string][]map[string]any{"listener": {identifierProbeCall(http.MethodGet, interest, http.StatusOK,
				&identifierCapturedRequest{EscapedPath: interest, RequestURI: interest, Header: map[string]any{}})}},
			Window: win,
		}}
	}
	answer := func(win identifierTimeWindow) identifierObservedAnswer {
		return identifierObservedAnswer{Method: http.MethodPatch, Status: http.StatusOK, Header: http.Header{}, Body: []byte("{}"), Window: win}
	}
	compare := func(head identifierBuiltRequest) identifierComparisonResult {
		base := sent(baseWin, "After", "/v1/interests/K-1")
		return identifierRefusalBuildBToH(answer(baseWin), answer(headWin), base, head, newIdentifierIDBinder(), identifierEffectConfig{})
	}
	sessionNode := func(req identifierBuiltRequest) identifierBuiltRequest {
		req.inventoryEffects.Tables["graph_nodes"] = []r4TableRow{{Key: "kind=session,id=" + actRowFollowerTarget, Columns: map[string]any{
			"operation": "added",
			"after": map[string]any{"kind": "session", "id": actRowFollowerTarget, "visibility": "visible", "state": "live",
				"made_at": headWin.Start.Add(time.Second).Format(time.RFC3339Nano)},
		}}}
		return req
	}
	if res := compare(sent(headWin, "After", "/v1/interests/K-1")); !res.Equal {
		t.Fatalf("equal answers whose effects agree must compare equal: %v", res.Differences)
	}
	for _, c := range []struct {
		name, at string
		head     identifierBuiltRequest
	}{
		{"one-row", "table:issues[", sent(headWin, "Changed", "/v1/interests/K-1")},
		{"one-call", "effect:listener-calls[", sent(headWin, "After", "/v1/interests/K-2")},
		{"an-h-only-session-node", "table:graph_nodes[kind=session,id=" + actRowFollowerTarget + "] unexpected extra row on right", sessionNode(sent(headWin, "After", "/v1/interests/K-1"))},
	} {
		t.Run(c.name, func(t *testing.T) {
			res := compare(c.head)
			if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, c.at) }) {
				t.Fatalf("equal answers whose effects differ must fail at %s: %v", c.at, res.Differences)
			}
		})
	}
}

// effectConfig is how a refusal-build comparison of req's case binds its request effects: by the
// keys that sign each credential a stack sends, the secret each stack signs its blob calls with,
// and, for a broadcast, the listener reads the route makes at once (identifierBroadcastLookups).
func (h *identifierRefusalsHarness) effectConfig(t *testing.T, req identifierBuiltRequest) identifierEffectConfig {
	keys, err := h.signingKeys()
	if err != nil {
		t.Logf("signed credentials of request effects stay unverified: %v", err)
	}
	return identifierEffectConfig{
		TokenKeys:       keys,
		S3Secret:        idRefS3Secret,
		ConcurrentCalls: identifierRouteConcurrentCalls(req.Method, req.Path),
	}
}

// signingKeys are the public keys of each issuer whose tokens a stack sends: the sign-in issuer's
// key set, read once from its discovery document, which signs the listener account token, and the
// GitHub App's key, which signs each App JWT under the App's client ID (internal/githubappjwt).
func (h *identifierRefusalsHarness) signingKeys() (map[string]*rsa.PublicKey, error) {
	h.tokenKeysOnce.Do(func() {
		h.tokenKeys = map[string]*rsa.PublicKey{}
		if h.Rig == nil {
			h.tokenKeysErr = fmt.Errorf("no shared rig")
			return
		}
		if h.Rig.githubKey != nil {
			h.tokenKeys[identifierTokenKeyName(idRefGitHubAppClientID, "")] = &h.Rig.githubKey.PublicKey
		}
		h.tokenKeysErr = readIssuerKeys(h.Rig.issuerURL, h.tokenKeys)
	})
	return h.tokenKeys, h.tokenKeysErr
}

// readIssuerKeys adds to keys each RSA key of the issuer at issuerURL, named by the issuer its
// discovery document states and the key's id (identifierTokenKeyName).
func readIssuerKeys(issuerURL string, keys map[string]*rsa.PublicKey) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	get := func(target string, into any) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("GET %s: status %d", target, resp.StatusCode)
		}
		return json.NewDecoder(resp.Body).Decode(into)
	}
	var discovery struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	if err := get(strings.TrimSuffix(issuerURL, "/")+"/.well-known/openid-configuration", &discovery); err != nil {
		return fmt.Errorf("read issuer discovery: %w", err)
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := get(discovery.JWKSURI, &set); err != nil {
		return fmt.Errorf("read issuer keys: %w", err)
	}
	for _, raw := range set.Keys {
		kid, key, err := identifierRSAJWK(raw)
		if err != nil {
			return fmt.Errorf("issuer key: %w", err)
		}
		if key != nil {
			keys[identifierTokenKeyName(discovery.Issuer, kid)] = key
		}
	}
	return nil
}

// sourceStack answers s with a pool on its database: s's own while s runs, and once it has stopped,
// a read pool the top-level test owns (readPool), set on s itself, so each record a builder keyed by
// s is still found by s.
func (h *identifierRefusalsHarness) sourceStack(t *testing.T, s *identifierRoleStack) (*identifierRoleStack, error) {
	pool, err := h.readPool(t, s)
	if err != nil {
		return nil, err
	}
	h.stackMu.Lock()
	defer h.stackMu.Unlock()
	if s.Pool == nil {
		s.Pool = pool
	}
	return s, nil
}

// bindWriteRecipientRows binds the generated values of each side's write_recipients to the rows its
// own request wrote on its own database (identifierBindWriteRecipients).
func bindWriteRecipientRows(req *identifierBuiltRequest, left, right *identifierRoleStack, leftAns, rightAns httpAnswer, leftWin, rightWin identifierTimeWindow, binder *identifierIDBinder) {
	rows := func(pool *pgxpool.Pool) identifierWriteRecipientRows {
		ctx := context.Background()
		return identifierWriteRecipientRows{
			Event: func(id int64) (string, time.Time, bool) {
				var kind string
				var at time.Time
				err := pool.QueryRow(ctx, `SELECT type, created_at FROM events WHERE id = $1`, id).Scan(&kind, &at)
				return kind, at, err == nil
			},
			Attempt: func(itemID string, attempt int64) (time.Time, bool) {
				var at time.Time
				if pool.QueryRow(ctx, `SELECT created_at FROM message_deliveries WHERE message_id::text = $1 AND attempt = $2`, itemID, attempt).Scan(&at) == nil {
					return at, true
				}
				err := pool.QueryRow(ctx, `SELECT created_at FROM comment_deliveries WHERE comment_id::text = $1 AND attempt = $2`, itemID, attempt).Scan(&at)
				return at, err == nil
			},
		}
	}
	if left == nil || right == nil || left.Pool == nil || right.Pool == nil {
		return
	}
	if req.IDPaths == nil {
		req.IDPaths = map[string]string{}
	}
	identifierBindWriteRecipients(leftAns.body, rightAns.body, leftWin, rightWin, rows(left.Pool), rows(right.Pool), binder, req.IDPaths)
}

// identifierFixtureTokenNames are the personal tokens of idRefPersonEmail that each stack's
// fixtures mint once on that stack: idref-person, idref-read and idref-settings at its start
// (signInAndMintTokens) and actrow-approve for the act family's approval forms
// (actRowEnsurePersonalApproveToken).
var identifierFixtureTokenNames = []string{"idref-person", "idref-read", "idref-settings", "actrow-approve"}

// bindFixtureTokenRows binds the id of each fixture token on left to its counterpart on right
// (identifierBindFixtureTokens), each side's own mint read from its own database
// (identifierOwnFixtureTokens). A request sent with one of them writes its id into the rows and
// messages it makes (an actor's act.token_id, a writing_check_events row's token_id), and no answer
// carries it. A read that fails, or a minted name that does not read as one row, fails the case by
// name. It also binds the own paths of the two stacks' GitHub stand-ins (identifierBindStandInPaths).
func bindFixtureTokenRows(t *testing.T, left, right *identifierRoleStack, binder *identifierIDBinder) {
	t.Helper()
	if left.Probes != nil && right.Probes != nil {
		if err := identifierBindStandInPaths(left.Probes.GitHubURL, right.Probes.GitHubURL, binder); err != nil {
			t.Errorf("%s-to-%s GitHub stand-ins: %v", left.Role, right.Role, err)
		}
	}
	rows := func(s *identifierRoleStack) (map[string][]identifierFixtureTokenRow, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return identifierOwnFixtureTokens(ctx, s.Pool, identifierStackMintsOf(s))
	}
	lRows, err := rows(left)
	if err != nil {
		t.Errorf("%s-to-%s fixture tokens: read %s's own: %v", left.Role, right.Role, left.Role, err)
		return
	}
	rRows, err := rows(right)
	if err != nil {
		t.Errorf("%s-to-%s fixture tokens: read %s's own: %v", left.Role, right.Role, right.Role, err)
		return
	}
	identifierBindFixtureTokens(lRows, rRows, binder)
}

// identifierStackMintsOf is a copy of the SHA-256 of each secret s minted, by fixture token name
// (identifierStackMints).
func identifierStackMintsOf(s *identifierRoleStack) map[string][][]byte {
	identifierStackMints.mu.Lock()
	defer identifierStackMints.mu.Unlock()
	out := map[string][][]byte{}
	for name, hashes := range identifierStackMints.hashes[s] {
		out[name] = slices.Clone(hashes)
	}
	return out
}

// identifierOwnFixtureTokens reads, for each fixture token name in mints, a stack's secrets'
// SHA-256 by name, the one row of the fixture person's tokens whose token_hash is among that name's,
// with its table and id: on a database W seeded before H upgraded it, each name has W's row and
// H's, and the hash tells the stack's own. A minted name that reads as any other count of rows
// fails naming it and the count; a name the stack minted none of reads no row.
func identifierOwnFixtureTokens(ctx context.Context, db r4FactReader, mints map[string][][]byte) (map[string][]identifierFixtureTokenRow, error) {
	var names []string
	var hashes [][]byte
	for _, name := range slices.Sorted(maps.Keys(mints)) {
		names = append(names, name)
		hashes = append(hashes, mints[name]...)
	}
	out := map[string][]identifierFixtureTokenRow{}
	if len(names) == 0 {
		return out, nil
	}
	found, err := db.Query(ctx, `
		SELECT 'agent_tokens', name, id::text FROM agent_tokens WHERE owner = $1 AND name = ANY($2) AND token_hash = ANY($3::bytea[])
		UNION ALL
		SELECT 'agent_read_tokens', name, id::text FROM agent_read_tokens WHERE owner = $1 AND name = ANY($2) AND token_hash = ANY($3::bytea[])`,
		idRefPersonEmail, names, hashes)
	if err != nil {
		return nil, err
	}
	defer found.Close()
	for found.Next() {
		var table, name, id string
		if err := found.Scan(&table, &name, &id); err != nil {
			return nil, err
		}
		out[name] = append(out[name], identifierFixtureTokenRow{Table: table, ID: id})
	}
	if err := found.Err(); err != nil {
		return nil, err
	}
	var wrong []string
	for _, name := range names {
		if len(out[name]) != 1 {
			wrong = append(wrong, fmt.Sprintf("%s reads as %d rows among the %d tokens the stack minted under it", name, len(out[name]), len(mints[name])))
		}
	}
	if len(wrong) > 0 {
		return nil, fmt.Errorf("want one row of each fixture token the stack minted: %s", strings.Join(wrong, "; "))
	}
	return out, nil
}

// TestIdentifierFixtureTokenRowsReadEachStacksOwnMint holds the fixture token binding's read
// (identifierOwnFixtureTokens) on a database W seeded before H upgraded it, where each fixture name
// has W's row and H's: each stack's own hashes read its own row of each name it minted, and W's ids
// bind to H's (identifierBindFixtureTokens). A name the stack minted twice and a hash no row holds
// fail naming the name, and a name the stack minted none of reads no row.
func TestIdentifierFixtureTokenRowsReadEachStacksOwnMint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	hash := func(secret string) []byte {
		sum := sha256.Sum256([]byte(secret))
		return sum[:]
	}
	tables := map[string]string{"idref-person": "agent_tokens", "idref-read": "agent_read_tokens", "idref-settings": "agent_tokens", "actrow-approve": "agent_tokens"}
	scopes := map[string]string{"agent_tokens": "person", "agent_read_tokens": "read"}
	ids := map[string]map[string]string{"W": {}, "H": {}}
	mints := map[string]map[string][][]byte{"W": {}, "H": {}}
	for _, role := range []string{"W", "H"} {
		for _, name := range identifierFixtureTokenNames {
			secret := role + "-" + name
			var id string
			if err := database.Pool.QueryRow(ctx, `insert into `+tables[name]+` (owner, name, token_hash, prefix, scopes)
				values ($1, $2, $3, $4, array[$5::text]) returning id::text`, idRefPersonEmail, name, hash(secret), secret, scopes[tables[name]]).Scan(&id); err != nil {
				t.Fatalf("seed %s's %s: %v", role, name, err)
			}
			ids[role][name] = id
			mints[role][name] = [][]byte{hash(secret)}
		}
	}
	for name, table := range tables {
		var byName int
		if err := database.Pool.QueryRow(ctx, `select count(*) from `+table+` where owner = $1 and name = $2`, idRefPersonEmail, name).Scan(&byName); err != nil || byName != 2 {
			t.Fatalf("the upgraded database must hold W's row and H's of %s: %d, %v", name, byName, err)
		}
	}
	own := map[string]map[string][]identifierFixtureTokenRow{}
	for _, role := range []string{"W", "H"} {
		rows, err := identifierOwnFixtureTokens(ctx, database.Pool, mints[role])
		if err != nil {
			t.Fatalf("%s's own fixture tokens: %v", role, err)
		}
		for name, table := range tables {
			if want := []identifierFixtureTokenRow{{Table: table, ID: ids[role][name]}}; !slices.Equal(rows[name], want) {
				t.Fatalf("%s's %s reads %v, want its own row %v", role, name, rows[name], want)
			}
		}
		own[role] = rows
	}
	binder := newIdentifierIDBinder()
	identifierBindFixtureTokens(own["W"], own["H"], binder)
	for name, table := range tables {
		if source, ok := binder.match(ids["W"][name], ids["H"][name]); !ok || source != table+".id" {
			t.Fatalf("W's %s must bind to H's: %q %t", name, source, ok)
		}
	}
	if rows, err := identifierOwnFixtureTokens(ctx, database.Pool, map[string][][]byte{}); err != nil || len(rows) != 0 {
		t.Fatalf("a stack that minted no fixture token must read no row: %v, %v", rows, err)
	}
	for _, c := range []struct {
		name, want string
		mints      map[string][][]byte
	}{
		{"a-name-the-stack-minted-twice", "idref-person reads as 2 rows among the 2 tokens", map[string][][]byte{"idref-person": {hash("W-idref-person"), hash("H-idref-person")}}},
		{"a-hash-no-row-holds", "actrow-approve reads as 0 rows among the 1 tokens", map[string][][]byte{"actrow-approve": {hash("never-minted")}, "idref-read": mints["H"]["idref-read"]}},
	} {
		_, err := identifierOwnFixtureTokens(ctx, database.Pool, c.mints)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s must fail naming %q: %v", c.name, c.want, err)
		}
		t.Logf("must-fail control %s: %v", c.name, err)
	}
}

// identifierWarningSeedGroup is a run of consecutive registered W seeders that share their need of
// the GitHub App (identifierWarningSeedHook.App), which one W process runs.
type identifierWarningSeedGroup struct {
	App     bool
	Seeders []identifierWarningSeedHook
}

// identifierWarningSeedGroups splits seeders, in registration order, into its runs of consecutive
// seeders of one need. The seeders run in registration order across the groups too, so each meets
// the rows the seeders before it wrote and none of those the seeders after it write, as on one
// process.
func identifierWarningSeedGroups(seeders []identifierWarningSeedHook) []identifierWarningSeedGroup {
	var groups []identifierWarningSeedGroup
	for _, seeder := range seeders {
		if n := len(groups); n > 0 && groups[n-1].App == seeder.App {
			groups[n-1].Seeders = append(groups[n-1].Seeders, seeder)
			continue
		}
		groups = append(groups, identifierWarningSeedGroup{App: seeder.App, Seeders: []identifierWarningSeedHook{seeder}})
	}
	return groups
}

// identifierAppRoutes is the route of each inventory entry whose builder needs the GitHub App
// (registerIdentifierGitHubEntries), as Dispatch's access line names it ("METHOD pattern"): a route
// that reads GitHub through the App, or whose fixture does.
func identifierAppRoutes(inv identifierInventoryFile) map[string]bool {
	idRefRegistryMu.Lock()
	defer idRefRegistryMu.Unlock()
	routes := map[string]bool{}
	for _, entry := range inv.Entries {
		if idRefGitHubEntries[entry.ID] {
			routes[entry.Method+" "+entry.Pattern] = true
		}
	}
	return routes
}

// identifierSeederRoutes is each route the requests of each seeder reached on one W process, by
// seeder, from the process's own access lines ("dispatch: request", with its method and route): a
// line belongs to the last of names whose start (started, in the same order) its time has reached.
// A line before the first start is the process's own start's.
func identifierSeederRoutes(output string, names []string, started []time.Time) map[string][]string {
	routes := map[string][]string{}
	for line := range strings.Lines(output) {
		parts := identifierProcessLogLine.FindStringSubmatch(strings.TrimRight(line, "\n"))
		if parts == nil || parts[2] != "dispatch: request" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, parts[1])
		if err != nil {
			continue
		}
		owner := -1
		for i, start := range started {
			if !at.Before(start.Truncate(time.Millisecond)) {
				owner = i
			}
		}
		if owner < 0 {
			continue
		}
		attrs := map[string]string{}
		for _, attr := range identifierProcessLogAttr.FindAllStringSubmatch(parts[3], -1) {
			attrs[attr[1]] = strings.Trim(attr[2], `"`)
		}
		routes[names[owner]] = append(routes[names[owner]], attrs["method"]+" "+attrs["route"])
	}
	return routes
}

// identifierAppRoutesReached is each route of appRoutes among routes, once, in the order first
// reached.
func identifierAppRoutesReached(routes []string, appRoutes map[string]bool) []string {
	var reached []string
	for _, route := range routes {
		if appRoutes[route] && !slices.Contains(reached, route) {
			reached = append(reached, route)
		}
	}
	return reached
}

// identifierSeedNeedFaults names each seeder of a group without the GitHub App whose requests
// reached a route of appRoutes: W answered it without the App, so what the seeder wrote or observed
// is not what W writes or answers with it.
func identifierSeedNeedFaults(group identifierWarningSeedGroup, routes map[string][]string, appRoutes map[string]bool) []string {
	if group.App {
		return nil
	}
	var faults []string
	for _, seeder := range group.Seeders {
		if reached := identifierAppRoutesReached(routes[seeder.Name], appRoutes); len(reached) > 0 {
			faults = append(faults, fmt.Sprintf("W seeder %s is registered without the GitHub App (identifierWarningSeedHook.App), but its requests reached %s, which read GitHub through it, on a W process without it", seeder.Name, strings.Join(reached, ", ")))
		}
	}
	return faults
}

// identifierProcessHandover reads, from each process's own log, that role's process that stopped
// deregistered ("deregistered this server process", cmd/dispatch/registry.go:119 at W 6cece6d2,
// :186 at B d00d0711 and H) before role's process started on the same database registered (:82 at
// W, :100 at B and H), so no two of its processes served the database at once, and answers the
// record of it.
func identifierProcessHandover(role, stopped, started string) (string, error) {
	before, after := identifierStackProcessOf(stopped), identifierStackProcessOf(started)
	switch {
	case before.Deregistered.IsZero():
		return "", fmt.Errorf("the %s process %q that stopped logged no deregistration of itself", role, before.Instance)
	case after.Registered.IsZero():
		return "", fmt.Errorf("the %s process started after %q logged no registration of itself", role, before.Instance)
	case !after.Registered.After(before.Deregistered):
		return "", fmt.Errorf("%s process %q registered at %s, not after %s process %q deregistered at %s: two %s processes served the database at once",
			role, after.Instance, after.Registered.Format(time.RFC3339Nano), role, before.Instance, before.Deregistered.Format(time.RFC3339Nano), role)
	}
	return fmt.Sprintf("%s process %q deregistered at %s before %s process %q registered at %s",
		role, before.Instance, before.Deregistered.Format(time.RFC3339Nano), role, after.Instance, after.Registered.Format(time.RFC3339Nano)), nil
}

// identifierWarningPruneAge and identifierWarningPruneInterval are W's processes.PruneAge and
// processes.PruneInterval (internal/dispatch/processes/processes.go:73 and :75 at W 6cece6d2): once
// each interval, under a lease, W's prune loop deletes each registry row whose heartbeat is older
// than the age (RunPrune, :769-778 at W).
const (
	identifierWarningPruneAge      = 10 * time.Minute
	identifierWarningPruneInterval = time.Minute
)

// identifierForeignRegistrations is the failure of a W seeding process whose database's registry of
// server processes holds, as the process ends, a row of any process but own, the instance its log
// registered, naming each such row with what the logs of the processes launched on the database
// say of it (identifierLaunchedProcesses); nil where every row is own's. A row no process
// deregistered stays until its heartbeat is identifierWarningPruneAge old, and then whichever
// process holds the prune's lease deletes it on that process's own timer, which can fall inside a
// window.
func identifierForeignRegistrations(own string, rows []string, launched []identifierStackProcess) error {
	if own == "" {
		return errors.New("the process logged no registration of itself, so its own registry row cannot be told from another process's")
	}
	var foreign []string
	for _, instance := range rows {
		if instance == own {
			continue
		}
		said := "no process launched on the database logged registering it"
		for _, process := range launched {
			if process.Instance != instance {
				continue
			}
			said = "registered at " + process.Registered.Format(time.RFC3339Nano) + ", never deregistered"
			if !process.Deregistered.IsZero() {
				said = "registered at " + process.Registered.Format(time.RFC3339Nano) + ", deregistered at " + process.Deregistered.Format(time.RFC3339Nano)
			}
		}
		foreign = append(foreign, fmt.Sprintf("%q (%s)", instance, said))
	}
	if len(foreign) == 0 {
		return nil
	}
	return fmt.Errorf("as process %q ends, server_processes holds %d rows of other processes: %s", own, len(foreign), strings.Join(foreign, "; "))
}

// foreignRegistrations reads the registry of server processes on s's database and answers
// identifierForeignRegistrations of it for s's current process.
func (s *identifierRoleStack) foreignRegistrations(ctx context.Context) error {
	rows, err := s.Pool.Query(ctx, `SELECT instance::text FROM server_processes ORDER BY instance`)
	if err != nil {
		return fmt.Errorf("read server_processes: %w", err)
	}
	instances, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read server_processes: %w", err)
	}
	return identifierForeignRegistrations(identifierStackProcessOf(s.Process.Output.String()).Instance, instances, identifierLaunchedProcesses(s.DatabaseURL))
}

// identifierWarningSeedRun is one W process of the legacy seeding: the group it runs, its place
// among the processes, when it launched, and when each seeder of the group it ran started and
// ended.
type identifierWarningSeedRun struct {
	group          identifierWarningSeedGroup
	label          string
	launched       time.Time
	started, ended []time.Time
}

// finish records run from the log of its process once the process has exited: each seeder it ran,
// how long the seeder took and each route of appRoutes its requests reached, then the group's
// line, which for a process with the GitHub App holds its time against its rate-reading window. A
// seeder that ran without the App and reached a route of appRoutes fails the seeding, named.
func (run *identifierWarningSeedRun) finish(t *testing.T, role string, process *dispatchProcess, appRoutes map[string]bool) {
	t.Helper()
	elapsed := time.Since(run.launched)
	names := make([]string, len(run.group.Seeders))
	for i, seeder := range run.group.Seeders {
		names[i] = seeder.Name
	}
	routes := identifierSeederRoutes(process.Output.String(), names[:len(run.started)], run.started)
	for i, name := range names[:len(run.started)] {
		took := "stopped the seeding"
		if i < len(run.ended) {
			took = run.ended[i].Sub(run.started[i]).Round(time.Millisecond).String()
		}
		t.Logf("legacy-warning-seed role=%s process=%s app=%t seeder=%s took=%s app_routes=%q", role, run.label, run.group.App, name, took, identifierAppRoutesReached(routes[name], appRoutes))
	}
	for _, fault := range identifierSeedNeedFaults(run.group, routes, appRoutes) {
		t.Errorf("legacy W seeding: %s", fault)
	}
	if !run.group.App {
		t.Logf("legacy-warning-seed role=%s without the GitHub App elapsed=%s process=%s seeders=%s", role, elapsed.Round(time.Millisecond), run.label, strings.Join(names, ","))
		return
	}
	t.Logf("App entry group legacy-warning-seed role=%s elapsed=%s window=10m process=%s seeders=%s", role, elapsed.Round(time.Millisecond), run.label, strings.Join(names, ","))
	if elapsed >= 10*time.Minute {
		t.Errorf("App entry group legacy-warning-seed role=%s outlasted its rate-reading window: %s (process=%s)", role, elapsed, run.label)
	}
}

// seedWarningOnce seeds db with every registered W seeder, in registration order, on one W stack
// whose Dispatch process serves the GitHub App only while a group of seeders that need it runs
// (identifierWarningSeedGroups). Between two groups the process stops by its own shutdown and W
// starts again, with the App or without it, on the same database, NATS and listener, once the
// stopped process's log shows it deregistered (identifierProcessHandover). A process with the App
// gets the 10 minutes before its App's second rate reading: the reading runs as the process starts
// and then every githubrate.Interval, 10 minutes at W 6cece6d2 (githubrate/githubrate.go:42, by
// NextWithin, :612-613, from cmd/dispatch/ratereading.go:181-189), since the GitHub stand-in lists
// no installation whose counter reset could bring it sooner. Each process ends with its database's
// registry of server processes holding its own row alone (identifierForeignRegistrations), so no
// later window holds the prune of a row the seeding left.
func (h *identifierRefusalsHarness) seedWarningOnce(t, owner *testing.T, db string) {
	t.Helper()
	if h.warningSeeded {
		return
	}
	idRefRegistryMu.Lock()
	seeders := slices.Clone(idRefWarningSeedHooks)
	idRefRegistryMu.Unlock()
	groups := identifierWarningSeedGroups(seeders)
	appRoutes := identifierAppRoutes(h.Inventory)
	var (
		w       *identifierRoleStack
		run     *identifierWarningSeedRun
		running string
	)
	defer func() {
		if running != "" {
			t.Errorf("legacy W seeding: W seeder %s stopped the seeding on W process %s", running, run.label)
		}
		if w != nil {
			w.stop(t)
			run.finish(t, w.Role, w.Process, appRoutes)
		}
	}()
	endProcess := func() {
		w.quiesce(t, "legacy W seeds of W process "+run.label)
		if err := w.foreignRegistrations(context.Background()); err != nil {
			t.Errorf("legacy W seeding, W process %s: %v", run.label, err)
		}
	}
	for i, group := range groups {
		next := &identifierWarningSeedRun{group: group, label: fmt.Sprintf("%d/%d", i+1, len(groups))}
		if w == nil {
			next.launched, run = time.Now(), next
			w = startIdentifierRoleStackWith(owner, h.Inputs.Warning.Role, h.Inputs.Warning, h.Rig, identifierStackOptions{DatabaseURL: db, GitHub: group.App})
			if group.App {
				w.githubWindowStart = next.launched
			}
		} else {
			endProcess()
			var stopped *dispatchProcess
			w.relaunch(owner, group.App, func(p *dispatchProcess) {
				stopped = p
				run.finish(t, w.Role, p, appRoutes)
				next.launched, run = time.Now(), next
			})
			testwait.Until(t, "legacy W seeding: W process "+run.label+" to log its registration", func() (fmt.Stringer, bool) {
				return w.Process.Output, !identifierStackProcessOf(w.Process.Output.String()).Registered.IsZero()
			})
			record, err := identifierProcessHandover("W", stopped.Output.String(), w.Process.Output.String())
			if err != nil {
				t.Fatalf("legacy W seeding, W process %s: %v", run.label, err)
			}
			t.Logf("legacy-warning-seed role=%s process=%s: %s", w.Role, run.label, record)
		}
		for _, seeder := range group.Seeders {
			running = seeder.Name
			run.started = append(run.started, time.Now())
			seeder.Seed(t, w)
			run.ended = append(run.ended, time.Now())
			running = ""
		}
	}
	if w != nil {
		endProcess()
	}
	h.warningSeeded = true
}

// TestIdentifierWarningSeedingRunsEachSeederWhereItsNeedSays holds the legacy W seeding's split
// (seedWarningOnce) without a stack: the seeders run in registration order, each run of seeders of
// one need on one W process, with the GitHub App only for the seeders that need it; the record of
// a process reads each seeder's requests to routes that read GitHub through the App from the
// process's access lines, so a seeder registered without the App that needs it is named; each
// process deregistered, by its own log, before the next one registered; and each process ends with
// the registry holding its own row alone. Its wrong inputs are a registry that declares an App
// seeder without the App, logs of two W processes that served the database at once, and a registry
// that holds, as a process ends, the row of a process killed without deregistering.
func TestIdentifierWarningSeedingRunsEachSeederWhereItsNeedSays(t *testing.T) {
	const (
		sourcePut   = "PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}"
		deployPost  = "POST /api/v1/deploys"
		deliveryPut = "PUT /api/v1/settings/delivery"
	)
	appRoutes := map[string]bool{sourcePut: true, deployPost: true, deliveryPut: true}
	// The constructed seeders stand for the registered ones, in their order, each reaching the
	// kinds of route its namesake's requests reach.
	order := []string{"keyed", "legacy", "misc", "baselines", "legacy-readers", "replay", "wholeset"}
	reaches := map[string][]string{
		"keyed":          {"POST /api/v1/issues", sourcePut, deployPost},
		"legacy":         {"POST /api/v1/issues", deployPost},
		"misc":           {"POST /api/v1/issues", "PUT /api/v1/me/issues/{key}/state"},
		"baselines":      {"GET /api/v1/inbox", "HEAD /api/v1/inbox"},
		"legacy-readers": {"POST /api/v1/issues", deliveryPut},
		"replay":         {"POST /api/v1/me/agent-tokens"},
		"wholeset":       {"PATCH /api/v2/me/marks/{kind}/{id}", deliveryPut},
	}
	registry := func(app ...string) []identifierWarningSeedHook {
		hooks := make([]identifierWarningSeedHook, 0, len(order))
		for _, name := range order {
			hooks = append(hooks, identifierWarningSeedHook{Name: name, App: slices.Contains(app, name), Seed: func(*testing.T, *identifierRoleStack) {}})
		}
		return hooks
	}
	stamp := func(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z07:00") }
	access := func(at time.Time, route string) string {
		method, pattern, _ := strings.Cut(route, " ")
		return fmt.Sprintf("time=%s level=INFO msg=\"dispatch: request\" method=%s route=%s path=%s status=200\n", stamp(at), method, pattern, pattern)
	}
	// seed runs groups as seedWarningOnce runs them, one W process each, whose log holds an access
	// line of its own start before its first seeder and one of each route each seeder reaches,
	// each seeder a second after the one before it. It answers whether the process each seeder ran
	// on had the App, the routes the record reads for each seeder, and the faults it names.
	seed := func(groups []identifierWarningSeedGroup) (map[string]bool, map[string][]string, []string) {
		ranWithApp, routes := map[string]bool{}, map[string][]string{}
		var faults []string
		at := time.Date(2026, 12, 15, 3, 48, 22, 0, time.UTC)
		for _, group := range groups {
			output := access(at, "POST /api/v1/me/agent-tokens")
			var names []string
			var started []time.Time
			for _, seeder := range group.Seeders {
				at = at.Add(time.Second)
				names, started = append(names, seeder.Name), append(started, at)
				for i, route := range reaches[seeder.Name] {
					output += access(at.Add(time.Duration(i+1)*time.Millisecond), route)
				}
				ranWithApp[seeder.Name] = group.App
			}
			read := identifierSeederRoutes(output, names, started)
			maps.Copy(routes, read)
			faults = append(faults, identifierSeedNeedFaults(group, read, appRoutes)...)
			at = at.Add(time.Second)
		}
		return ranWithApp, routes, faults
	}
	describe := func(groups []identifierWarningSeedGroup) string {
		var parts []string
		for _, group := range groups {
			var names []string
			for _, seeder := range group.Seeders {
				names = append(names, seeder.Name)
			}
			parts = append(parts, fmt.Sprintf("app=%t:%s", group.App, strings.Join(names, ",")))
		}
		return strings.Join(parts, " | ")
	}

	t.Run("each-seeder-runs-on-a-process-that-meets-its-need", func(t *testing.T) {
		groups := identifierWarningSeedGroups(registry("keyed", "legacy", "legacy-readers", "wholeset"))
		const want = "app=true:keyed,legacy | app=false:misc,baselines | app=true:legacy-readers | app=false:replay | app=true:wholeset"
		if got := describe(groups); got != want {
			t.Errorf("groups %s, want %s: registration order, each run of one need on one process", got, want)
		}
		ranWithApp, routes, faults := seed(groups)
		if len(faults) != 0 {
			t.Errorf("a registry that declares each seeder's need named faults: %q", faults)
		}
		for _, name := range order {
			reached := identifierAppRoutesReached(routes[name], appRoutes)
			if ranWithApp[name] != (len(reached) > 0) {
				t.Errorf("seeder %s reached %q and ran on a process with app=%t", name, reached, ranWithApp[name])
			}
		}
	})

	t.Run("an-app-seeder-registered-without-the-app-is-named", func(t *testing.T) {
		ranWithApp, routes, faults := seed(identifierWarningSeedGroups(registry("keyed", "legacy", "legacy-readers")))
		if ranWithApp["wholeset"] || !slices.Contains(routes["wholeset"], deliveryPut) {
			t.Errorf("the record of the process without the App does not hold wholeset's %s: app=%t routes=%q", deliveryPut, ranWithApp["wholeset"], routes["wholeset"])
		}
		if len(faults) != 1 || !strings.Contains(faults[0], "W seeder wholeset ") {
			t.Errorf("a registry that declares the App seeder wholeset without the App passed or named another seeder: faults %q", faults)
		}
	})

	t.Run("each-process-deregisters-before-the-next-registers", func(t *testing.T) {
		at := time.Date(2026, 12, 15, 3, 48, 22, 0, time.UTC)
		line := func(offset time.Duration, msg, instance string) string {
			return fmt.Sprintf("time=%s level=INFO msg=%q instance=%s\n", stamp(at.Add(offset)), msg, instance)
		}
		const registered, deregistered = "dispatch: registered this server process", "dispatch: deregistered this server process"
		stopped := line(0, registered, "w-app") + line(3*time.Minute, deregistered, "w-app")
		if _, err := identifierProcessHandover("W", stopped, line(3*time.Minute+2*time.Second, registered, "w-plain")); err != nil {
			t.Errorf("a process that registered after the stopped one deregistered: %v", err)
		}
		for _, c := range []struct{ name, stopped, started, names string }{
			{"registered-while-the-stopped-one-served", stopped, line(time.Minute, registered, "w-plain"), `"w-plain" registered`},
			{"the-stopped-one-never-deregistered", line(0, registered, "w-app"), line(4*time.Minute, registered, "w-plain"), `"w-app" that stopped`},
			{"the-started-one-never-registered", stopped, "", `after "w-app"`},
		} {
			if _, err := identifierProcessHandover("W", c.stopped, c.started); err == nil || !strings.Contains(err.Error(), c.names) {
				t.Errorf("%s: handover answered %v, want a failure naming %s", c.name, err, c.names)
			}
		}
	})

	t.Run("each-process-ends-holding-only-its-own-registry-row", func(t *testing.T) {
		at := time.Date(2026, 12, 16, 5, 46, 24, 0, time.UTC)
		line := func(offset time.Duration, msg, instance string) string {
			return fmt.Sprintf("time=%s level=INFO msg=%q instance=%s\n", stamp(at.Add(offset)), msg, instance)
		}
		const registered = "dispatch: registered this server process"
		launched := []identifierStackProcess{
			identifierStackProcessOf(line(0, registered, "w-seeding")),
			identifierStackProcessOf(line(97*time.Second, registered, "w-killed")),
		}
		err := identifierForeignRegistrations("w-seeding", []string{"w-killed", "w-seeding"}, launched)
		if err == nil || !strings.Contains(err.Error(), `"w-killed" (registered at 2026-12-16T05:48:01Z, never deregistered)`) {
			t.Errorf("a process killed without deregistering left its row as the seeding process ends, and the check answered %v, want a failure naming the row and its process", err)
		}
		if err := identifierForeignRegistrations("w-seeding", []string{"w-seeding"}, launched); err != nil {
			t.Errorf("a registry holding the process's own row alone fails: %v", err)
		}
		if err := identifierForeignRegistrations("w-seeding", []string{"w-seeding", "w-unlaunched"}, launched); err == nil || !strings.Contains(err.Error(), `"w-unlaunched" (no process launched on the database logged registering it)`) {
			t.Errorf("a row no launched process logged is not named so: %v", err)
		}
		if err := identifierForeignRegistrations("", []string{"w-seeding"}, launched); err == nil {
			t.Error("a process that logged no registration of itself passes the check")
		}
	})

	t.Run("the-app-routes-hold-each-app-seeders-route", func(t *testing.T) {
		routes := identifierAppRoutes(loadIdentifierInventory(t))
		for _, route := range []string{sourcePut, deployPost, deliveryPut} {
			if !routes[route] {
				t.Errorf("no registered GitHub entry names %s, which an App seeder sends, so a seeder without the App that sent it would pass", route)
			}
		}
	})
}

func (h *identifierRefusalsHarness) ensureWarningStack(t *testing.T) *identifierRoleStack {
	t.Helper()
	h.stackMu.Lock()
	defer h.stackMu.Unlock()
	if h.Warning != nil && !h.Warning.stopped {
		return h.Warning
	}
	if h.WarningDB != "" {
		t.Fatalf("refusing to restart W on already-used database: W must never boot on a DB migrated beyond W")
	}
	owner := h.ownerT(t)
	h.WarningDB = storetest.Empty(owner)
	h.Warning = startIdentifierRoleStack(owner, "W", h.Inputs.Warning, h.Rig, h.WarningDB)
	return h.Warning
}

// Legacy fixtures use a separate W database: App-backed seeders must not enable
// periodic GitHub work on the long-lived row stack or change its source bindings.
func (h *identifierRefusalsHarness) ensureUpgradedFromWarning(t *testing.T) *identifierRoleStack {
	t.Helper()
	h.stackMu.Lock()
	defer h.stackMu.Unlock()
	if h.Upgraded != nil && !h.Upgraded.stopped {
		return h.Upgraded
	}
	owner := h.ownerT(t)
	// Run W seeding inline rather than inside a subtest so focused -run selectors
	// that omit a synthetic subtest name still seed before migrating to H-upgraded.
	h.UpgradedDB = storetest.Empty(owner)
	h.seedWarningOnce(t, owner, h.UpgradedDB)
	// B-own's copy, and legacy B's, are taken here, the one point where W has stopped and H has not
	// yet booted on it.
	if h.Inputs.Mode == idRefModeComplete && h.Inputs.holdsFamily(famMiscMixedBuildFamily, h.Inventory) {
		h.upgradedReference = famMiscReference(owner, h.UpgradedDB, "_ref")
	}
	if h.Inputs.Mode == idRefModeComplete && h.Inputs.holdsFamily(famLegacyFamily, h.Inventory) {
		famLegacyKeepReference(h, famMiscReference(owner, h.UpgradedDB, "_legacy_ref"))
	}
	h.holdUpgradedFill()
	h.Upgraded = startIdentifierRoleStackWith(owner, h.Inputs.Head.Role+"-upgraded", h.Inputs.Head, h.Rig, identifierStackOptions{DatabaseURL: h.UpgradedDB, inventoryPhase: "migration"})
	if !h.Upgraded.fillHeld() {
		t.Fatalf("%s launched on the upgraded database with no display tree fill hold", h.Upgraded.Role)
	}
	return h.Upgraded
}

// holdUpgradedFill marks the upgraded database, and B-own's copy of it where the run took one, to
// hold the display tree fill (holdFillOn) in every run, whichever families it holds, so no family's
// verdict on it depends on the hour an H or B process there started. It runs after W's seeding,
// whose fill passes on the new database, the first as its first process starts, at any hour, every
// copy carries with their record (the legacy family's copy needs that record), and before
// H-upgraded launches.
func (h *identifierRefusalsHarness) holdUpgradedFill() {
	h.Rig.holdFillOn(h.UpgradedDB)
	if h.upgradedReference != "" {
		h.Rig.holdFillOn(h.upgradedReference)
	}
}

// ensureBaseOn starts a migration-compatible B process on an existing database (e.g.
// h.UpgradedDB or h.Head.DatabaseURL), owned by the top-level test and memoised per db.
func (h *identifierRefusalsHarness) ensureBaseOn(t *testing.T, db string) *identifierRoleStack {
	t.Helper()
	if db == "" {
		t.Fatalf("ensureBaseOn requires a non-empty database URL")
	}
	if h.Inputs.Mode != idRefModeComplete {
		t.Fatalf("ensureBaseOn requires complete mode (B inputs), got mode=%q", h.Inputs.Mode)
	}
	h.stackMu.Lock()
	defer h.stackMu.Unlock()
	if h.Base != nil && !h.Base.stopped && h.Base.DatabaseURL == db {
		return h.Base
	}
	if h.baseOnDB == nil {
		h.baseOnDB = map[string]*identifierRoleStack{}
	}
	if existing := h.baseOnDB[db]; existing != nil && !existing.stopped {
		return existing
	}
	owner := h.ownerT(t)
	stack := startIdentifierRoleStack(owner, fmt.Sprintf("B-on-%d", len(h.baseOnDB)+1), h.Inputs.Base, h.Rig, db)
	if db == h.UpgradedDB && !stack.fillHeld() {
		t.Fatalf("%s launched on the upgraded database with no display tree fill hold", stack.Role)
	}
	h.baseOnDB[db] = stack
	return stack
}

func (h *identifierRefusalsHarness) ensureBaseStack(t *testing.T) *identifierRoleStack {
	t.Helper()
	h.stackMu.Lock()
	defer h.stackMu.Unlock()
	if h.Base != nil && !h.Base.stopped {
		return h.Base
	}
	owner := h.ownerT(t)
	h.Base = startIdentifierRoleStack(owner, "B", h.Inputs.Base, h.Rig, "")
	return h.Base
}

func (h *identifierRefusalsHarness) ensureHeadStack(t *testing.T) *identifierRoleStack {
	t.Helper()
	h.stackMu.Lock()
	defer h.stackMu.Unlock()
	if h.Head != nil && !h.Head.stopped {
		return h.Head
	}
	owner := h.ownerT(t)
	h.Head = startIdentifierRoleStack(owner, h.Inputs.Head.Role, h.Inputs.Head, h.Rig, "")
	return h.Head
}

func (h *identifierRefusalsHarness) ensureHookStack(t *testing.T, role string) *identifierRoleStack {
	t.Helper()
	h.stackMu.Lock()
	defer h.stackMu.Unlock()
	if h.hookStacks == nil {
		h.hookStacks = map[string]*identifierRoleStack{}
	}
	if existing := h.hookStacks[role]; existing != nil && !existing.stopped {
		return existing
	}
	var input identifierRoleInput
	switch role {
	case "W":
		input = h.Inputs.Warning
	case "B":
		if h.Inputs.Mode != idRefModeComplete {
			t.Fatalf("ensureHookStack(B) requires complete mode, got %q", h.Inputs.Mode)
		}
		input = h.Inputs.Base
	case "H", "P":
		input = h.Inputs.Head
	default:
		t.Fatalf("ensureHookStack: unknown role %q", role)
	}
	owner := h.ownerT(t)
	stack := startIdentifierRoleStackWith(owner, role+"-hook", input, h.Rig, identifierStackOptions{DisableNATS: true})
	h.hookStacks[role] = stack
	return stack
}

// readPool returns s's pool while s runs, and once s has stopped a pool on its database that the
// top-level test owns. Every App-backed entry keeps a W database of its own, so each read pool
// holds at most two connections and lets idle ones close.
func (h *identifierRefusalsHarness) readPool(t *testing.T, s *identifierRoleStack) (*pgxpool.Pool, error) {
	if s == nil {
		return nil, fmt.Errorf("no stack recorded")
	}
	if s.Pool != nil {
		return s.Pool, nil
	}
	h.stackMu.Lock()
	defer h.stackMu.Unlock()
	if h.warningReadPools == nil {
		h.warningReadPools = map[string]*pgxpool.Pool{}
	}
	pool := h.warningReadPools[s.DatabaseURL]
	if pool == nil {
		cfg, err := pgxpool.ParseConfig(s.DatabaseURL)
		if err != nil {
			return nil, err
		}
		cfg.MaxConns = 2
		cfg.MaxConnIdleTime = 10 * time.Second
		pool, err = pgxpool.NewWithConfig(context.Background(), cfg)
		if err != nil {
			return nil, err
		}
		h.ownerT(t).Cleanup(pool.Close)
		h.warningReadPools[s.DatabaseURL] = pool
	}
	return pool, nil
}

func TestIdentifierRefusalsLive(t *testing.T) {
	identifierArmWatchdog(t)
	identifierSetSoftMemoryLimit(t)
	inputs := loadIdentifierRefusalsInputs(t)
	if inputs.Mode != idRefModeWarningOnly {
		idRefEffectCapture.Store(true)
		t.Cleanup(func() { idRefEffectCapture.Store(false) })
	}
	inv, inventorySHA256 := readIdentifierInventory(t)
	coverage := newIdentifierCoverageTracker()
	var rule *identifierEntryRule
	// Registered before every cleanup that can fail, so it runs after them and the record holds
	// the whole verdict.
	t.Cleanup(func() { writeIdentifierShardRecord(t, inputs, inventorySHA256, rule, coverage) })
	identifierMemTicker(t)
	identifierInventoryStart(t, map[string]string{
		"mode":                   inputs.Mode,
		"warning_commit":         inputs.Warning.DispatchCommit,
		"base_commit":            inputs.Base.DispatchCommit,
		"head_commit":            inputs.Head.DispatchCommit,
		"non_proof_dev_selector": inputs.DevSelector,
	})
	identifierInventoryProtect(idRefPersonEmail, idRefPersonGroup, idRefListenerAPIToken, idRefSharedAgentSess, idRefBrokerSession,
		idRefProjectKey, idRefGitHubOwner, idRefGitHubRepo, idRefGitHubFullRepo, idRefDispatchPrincipal, idRefCanonicalHost)
	byID := make(map[string]identifierInventoryEntry, len(inv.Entries))
	for _, e := range inv.Entries {
		byID[e.ID] = e
	}

	slotsNeeded := 2
	if inputs.Mode != idRefModeWarningOnly {
		// Up to H or P, B or a W seeder, the upgraded head, B-on-DB, and NATS-less hook stacks can run
		// at once.
		slotsNeeded = 7
	}
	dispatchSlots.reserve(t, slotsNeeded)

	rig := newIdentifierSharedRig(t, inputs.IssuerBin)
	rig.inventory = byID
	// The union scans every shard's public evidence for each token any shard protected
	// (identifierShardEvidenceLeaks), so the run keeps its own in a private file.
	t.Cleanup(func() { writeIdentifierProtectedTokens(t, inputs.EvidenceDir, rig.protectedTokens()) })
	// Registered before every stack's stop, so it runs once every request and scan of the run is
	// done: a token a family protects or scans after it sent the value still holds that send.
	t.Cleanup(func() {
		counts, findings := rig.loneCRSendFindings()
		t.Logf("lone-CR sends: %d sent with no side token: %d held by a protected token, %d by a token a layered leak scan looked for, %d by the lone-CR layer's scan of the enforcement build's answer, %d held by neither a protected nor a scanned token",
			counts.Recorded, counts.Protected, counts.Scanned, counts.LoneCRLayer, len(findings))
		for _, finding := range findings {
			t.Error(finding)
		}
	})
	h := &identifierRefusalsHarness{
		topT:       t,
		Inputs:     inputs,
		Inventory:  inv,
		ByID:       byID,
		Rig:        rig,
		Coverage:   coverage,
		baseOnDB:   map[string]*identifierRoleStack{},
		hookStacks: map[string]*identifierRoleStack{},
	}
	rig.nextUserAgent = h.nextUserAgent
	t.Cleanup(func() {
		h.stackMu.Lock()
		extraBases := make([]*identifierRoleStack, 0, len(h.baseOnDB))
		for _, s := range h.baseOnDB {
			extraBases = append(extraBases, s)
		}
		extraHooks := make([]*identifierRoleStack, 0, len(h.hookStacks))
		for _, s := range h.hookStacks {
			extraHooks = append(extraHooks, s)
		}
		h.stackMu.Unlock()
		for _, s := range extraHooks {
			s.stop(t)
		}
		for _, s := range extraBases {
			s.stop(t)
		}
		h.Head.stop(t)
		h.Base.stop(t)
		h.Upgraded.stop(t)
		h.Warning.stop(t)
	})
	idRefRegistryMu.Lock()
	builders := identifierWToBCapturingBuilders(idRefEntryBuilders)
	githubEntries := maps.Clone(idRefGitHubEntries)
	ownStackEntries := maps.Clone(idRefOwnStackEntries)
	familyOrder := slices.Clone(idRefFamilyOrder)
	families := make(map[string]identifierFamilyHook, len(idRefFamilies))
	maps.Copy(families, idRefFamilies)
	idRefRegistryMu.Unlock()

	builderIDs := make([]string, 0, len(builders))
	for id := range builders {
		builderIDs = append(builderIDs, id)
	}
	slices.Sort(builderIDs)

	// Validate every registered builder's forms against its inventory entry before running cases.
	formSpecs := map[string]map[string]identifierFormSpec{}
	for _, id := range builderIDs {
		reg := builders[id]
		entry, ok := byID[id]
		if !ok {
			continue
		}
		if entry.Unreachable {
			t.Fatalf("unreachable inventory entry %s must not register a request builder (%s)", id, entry.NoControl)
		}
		perEntry := make(map[string]identifierFormSpec, len(reg.Forms))
		for _, form := range reg.Forms {
			spec, err := classifyIdentifierForm(entry, byID, form)
			if err != nil {
				t.Fatalf("invalid form registration for %s: %v", id, err)
			}
			perEntry[form] = spec
		}
		formSpecs[id] = perEntry
	}
	entryRule := identifierEveryEntryRanRule(inputs.Mode, inv, builders, formSpecs, familyOrder, families, r4RegisteredCases())
	rule = &entryRule

	// 1. warning-build/<id>/<form> runs on W BEFORE any newer build touches W's DB. Every mode runs
	// W: production mode's W is the historical warning seed build, whose answers refusal-build
	// compares with P's.
	// Entries with warningBuild "absent" or "ignores" run under warning-build/not-applicable/<id>/<form>
	// as observed evidence only (never counted as warning passes).
	w := h.ensureWarningStack(t)
	t.Run("warning-build", func(t *testing.T) {
		runWarningEntry := func(t *testing.T, id string, reg registeredEntryBuilder, entry identifierInventoryEntry, applicable bool) {
			entryStack := w
			switch {
			case githubEntries[id]:
				entryStack = h.startGitHubEntryStack(t, id, inputs.Warning, entry.TestHook)
			case ownStackEntries[id]:
				entryStack = h.startEntryStack(t, inputs.Warning, identifierStackOptions{DisableNATS: entry.TestHook})
			}
			for _, form := range reg.Forms {
				spec := formSpecs[id][form]
				t.Run(form, func(t *testing.T) {
					identifierMemCase(t)
					identifierInventoryNoWToB(t, "warning-build runs W alone; refusal-build compares its stored answer with the other builds'")
					caseStart := time.Now()
					target := entryStack
					if entry.TestHook && entryStack == w {
						target = h.ensureHookStack(t, "W")
					}
					env := &identifierCaseEnv{Stack: target, Project: idRefProjectKey, Form: form, Seq: h.caseSeq(id, form)}
					req := reg.Builder(t, env, entry, form)
					if identifierRefusalBuildComparesWToB(inputs.Mode, spec.Class) || identifierRefusalBuildComparesWToHead(inputs.Mode, spec.Class) {
						req.inventoryEffects = &identifierRequestEffectDelta{}
						// W's router answers a route W lacks before it authenticates, so that window holds
						// no introspection to check, and keeps the wait.
						if entry.warningBuildMode() != "absent" {
							h.presentFreshBrokerToken(&req, id, form)
						}
					}
					if req.UserAgent == "" {
						req.UserAgent = h.nextUserAgent("w-" + id + "-" + form)
					}
					var before identifierEffectSnapshot
					if applicable && spec.Class == formClassCompat {
						target.openWindow(t, "W before "+id+"/"+form)
						before = captureEffectSnapshot(t, context.Background(), target.Pool, target.Probes, req.ExtraTables)
					}
					ans, wTE, win, logLines, wClocks := target.sendBuiltWitnessed(t, req)
					logs, err := parseDispatchLogOutput([]byte(strings.Join(logLines, "\n")))
					if err != nil {
						t.Fatalf("parse W logs: %v", err)
					}
					wObs := identifierObservedAnswer{Method: req.Method, Status: ans.status, Header: ans.header, TransferEncoding: wTE, Body: ans.body, Window: win, BuildCommit: target.Health.Commit, BuiltCommit: target.Input.DispatchCommit, HeadVolatileTimestamps: req.HeadVolatileTimestamps, Clocks: wClocks, Sent: target.sentRequest(req, entry.Pattern)}
					wObs.RequestEffects = req.inventoryEffects
					if strings.EqualFold(req.Method, http.MethodHead) && (!applicable || spec.Class != formClassCompat) {
						wObs.PairedGET = target.sendPairedGETWitnessed(t, "W "+id+"/"+form, req, ans, win, wClocks)
					}
					h.recordWarningAnswer(id, form, wObs)
					h.recordWarningSource(id, form, target)

					if !applicable {
						h.Coverage.recordWarningNotApplicable(id, spec.CanonicalForm)
						t.Logf("observed warning-build/not-applicable/%s/%s (warningBuild=%s warningSince=%s status=%d warnings=%d in %s)",
							id, form, entry.warningBuildMode(), entry.WarningSince, ans.status, len(logs.Warnings), time.Since(caseStart).Round(time.Millisecond))
						return
					}

					switch spec.Class {
					case formClassControl, formClassAnsweredBy:
						if ans.status != spec.WarningStatus {
							t.Fatalf("W %s %s (%s, class=%s): status=%d, want %d (body=%s)", req.Method, req.Path, form, spec.Class, ans.status, spec.WarningStatus, string(ans.body))
						}
						if spec.WarningCode != "" {
							if strings.EqualFold(req.Method, http.MethodHead) {
								if len(ans.body) != 0 {
									t.Fatalf("W %s (%s): HEAD refusal carried %d body bytes, want 0", id, form, len(ans.body))
								}
								assertWarningLogCount(t, "W", id, form, logs, req)
								t.Logf("observed warning-build/%s/%s HEAD refused on W as %d (expected code=%s; noControl=%s)",
									id, form, ans.status, spec.WarningCode, entry.NoControl)
							} else {
								rb, err := parseRefusalBody(ans.body)
								if err != nil {
									t.Fatalf("W %s (%s): warningCode refusal body invalid: %v", id, form, err)
								}
								if rb.Code != spec.WarningCode {
									t.Fatalf("W %s (%s): warningCode=%q, want %q", id, form, rb.Code, spec.WarningCode)
								}
								assertWarningLogCount(t, "W", id, form, logs, req)
								t.Logf("observed warning-build/%s/%s refused on W as %d %s (not accepted/stored; noControl=%s)",
									id, form, ans.status, rb.Code, entry.NoControl)
							}
						} else {
							assertWarningLogCount(t, "W", id, form, logs, req)
						}
					case formClassCompat:
						if ans.status != spec.Compat.Status {
							t.Fatalf("W %s %s (%s, compat): status=%d, want %d (body=%s)", req.Method, req.Path, form, ans.status, spec.Compat.Status, string(ans.body))
						}
						if strings.EqualFold(req.Method, http.MethodHead) {
							if len(ans.body) != 0 {
								t.Fatalf("W %s (%s, compat): HEAD response carried %d body bytes, want 0", id, form, len(ans.body))
							}
						} else if spec.Compat.Code != "" {
							rb, err := parseRefusalBody(ans.body)
							if err != nil {
								t.Fatalf("W %s (%s): compat refusal body invalid: %v", id, form, err)
							}
							if rb.Code != spec.Compat.Code {
								t.Fatalf("W %s (%s): compat code=%q, want %q", id, form, rb.Code, spec.Compat.Code)
							}
						}
						after := captureEffectSnapshot(t, context.Background(), target.Pool, target.Probes, req.ExtraTables)
						assertCompatEffectSnapshot(t, "W "+id+"/"+form, before, after, *spec.Compat, req.IdempotencyKey)
						if strings.EqualFold(req.Method, http.MethodHead) {
							wObs.PairedGET = target.sendPairedGETWitnessed(t, "W "+id+"/"+form, req, ans, win, wClocks)
							h.recordWarningAnswer(id, form, wObs)
						}
					case formClassOrdinary:
						if ans.status != spec.WarningStatus {
							t.Fatalf("W %s %s (%s): status=%d, want %d (body=%s)", req.Method, req.Path, form, ans.status, spec.WarningStatus, string(ans.body))
						}
						if len(logs.Warnings) != 0 {
							t.Errorf("W %s (%s): ordinary form must emit 0 identifier warnings, got %d", id, form, len(logs.Warnings))
						}
					case formClassLineEndings:
						if len(logs.Warnings) != 0 {
							t.Errorf("W %s (%s): %s form must emit 0 identifier warnings, got %d", id, form, form, len(logs.Warnings))
						}
					}

					if req.AfterWarningWrite != nil {
						req.AfterWarningWrite(t, target, ans)
					}
					h.Coverage.recordWarning(id, spec.CanonicalForm)
					t.Logf("case warning-build/%s/%s finished in %s (class=%s status=%d warnings=%d)", id, form, time.Since(caseStart).Round(time.Millisecond), spec.Class, ans.status, len(logs.Warnings))
				})
			}
		}

		var notApplicableIDs []string
		for _, id := range builderIDs {
			reg := builders[id]
			entry, ok := byID[id]
			if !ok || !inputs.holds(identifierShardUnit{Kind: identifierUnitEntry, Name: id}) {
				continue
			}
			if entry.warningBuildMode() != "reads" {
				notApplicableIDs = append(notApplicableIDs, id)
				continue
			}
			t.Run(id, func(t *testing.T) {
				runWarningEntry(t, id, reg, entry, true)
			})
		}
		if len(notApplicableIDs) > 0 {
			t.Run("not-applicable", func(t *testing.T) {
				for _, id := range notApplicableIDs {
					reg := builders[id]
					entry := byID[id]
					t.Run(id, func(t *testing.T) {
						runWarningEntry(t, id, reg, entry, false)
					})
				}
			})
		}
	})

	// W's row database stays at W for later source-column reads.
	if h.Warning != nil && !h.Warning.stopped && inputs.Mode != idRefModeWarningOnly {
		h.Warning.stop(t)
	}
	if hookW := h.hookStacks["W"]; hookW != nil && !hookW.stopped && inputs.Mode != idRefModeWarningOnly {
		hookW.stop(t)
	}

	// 2. refusal-build/<id>/<form> runs on H or P and compares each form P or H does not refuse with
	// W's stored answer (with B acceptance baseline and B-to-H comparison in complete mode).
	if inputs.Mode == idRefModeComplete || inputs.Mode == idRefModeProduction {
		head := h.ensureHeadStack(t)
		var base *identifierRoleStack
		if inputs.Mode == idRefModeComplete {
			base = h.ensureBaseStack(t)
		}
		t.Run("refusal-build", func(t *testing.T) {
			for _, id := range builderIDs {
				reg := builders[id]
				entry, ok := byID[id]
				if !ok || !inputs.holds(identifierShardUnit{Kind: identifierUnitEntry, Name: id}) {
					continue
				}
				t.Run(id, func(t *testing.T) {
					entryHead, entryBase := head, base
					switch {
					case githubEntries[id]:
						entryHead = h.startGitHubEntryStack(t, id, inputs.Head, entry.TestHook)
						if inputs.Mode == idRefModeComplete {
							entryBase = h.startGitHubEntryStack(t, id, inputs.Base, entry.TestHook)
						}
					case ownStackEntries[id]:
						entryHead = h.startEntryStack(t, inputs.Head, identifierStackOptions{DisableNATS: entry.TestHook})
						if inputs.Mode == idRefModeComplete {
							entryBase = h.startEntryStack(t, inputs.Base, identifierStackOptions{DisableNATS: entry.TestHook})
						}
					}
					for _, form := range reg.Forms {
						spec := formSpecs[id][form]
						t.Run(form, func(t *testing.T) {
							identifierMemCase(t)
							identifierInventoryLabel(t, id+"/"+form)
							h.markRefusalForm(id, form)
							defer h.releaseWarningEffects(id, form)
							if inputs.Mode == idRefModeProduction {
								identifierInventoryNotComparedReason(t, "no-b-in-mode", "production mode runs no B; refusal-build compares W's answer with P's, and a form P refuses is held to the approved refusal")
							}
							caseStart := time.Now()
							targetHead := entryHead
							targetBase := entryBase
							if entry.TestHook && entryHead == head {
								targetHead = h.ensureHookStack(t, h.Inputs.Head.Role)
								if inputs.Mode == idRefModeComplete {
									targetBase = h.ensureHookStack(t, "B")
								}
							}
							env := &identifierCaseEnv{Stack: targetHead, Project: idRefProjectKey, Form: form, Seq: h.caseSeq(id, form)}
							req := reg.Builder(t, env, entry, form)
							if req.UserAgent == "" {
								req.UserAgent = h.nextUserAgent("h-" + id + "-" + form)
							}

							switch spec.Class {
							case formClassControl, formClassAnsweredBy:
								targetHead.openWindow(t, targetHead.Role+" before "+id+"/"+form)
								before := captureEffectSnapshot(t, context.Background(), targetHead.Pool, targetHead.Probes, req.ExtraTables)
								ans, headWindow, logLines := targetHead.sendBuilt(t, req)
								after := captureEffectSnapshot(t, context.Background(), targetHead.Pool, targetHead.Probes, req.ExtraTables)
								headWant := identifierExpectedHeadRefusalOn(t, targetHead, req, entry.Method, entry.Pattern, entry.Branch, req.Path, spec.HeadStatus, spec.HeadCode, spec.RefusalField)
								assertIdentifierHeadRefusal(t, id+" ("+form+", class="+string(spec.Class)+")", headWant, req.Method, ans, headWindow)
								identifierLeakScan(t, id+"/"+form, req, ans, logLines, req.SideTokens)
								assertEffectSnapshotEqual(t, id+"/"+form, before, after)
								if strings.EqualFold(req.Method, http.MethodHead) {
									_ = targetHead.sendPairedGET(t, targetHead.Role+" "+id+"/"+form, req, ans, headWindow)
								}

								// Every entry (including warningBuild absent/ignores) asserts B's answer, W's warning-only acceptance or its control.base refusal, and B's warning line.
								if identifierRefusalBuildComparesWToB(inputs.Mode, spec.Class) && targetBase != nil {
									baseEnv := &identifierCaseEnv{Stack: targetBase, Project: idRefProjectKey, Form: form, Seq: env.Seq}
									baseReq := reg.Builder(t, baseEnv, entry, form)
									baseReq.inventoryEffects = &identifierRequestEffectDelta{}
									h.presentFreshBrokerToken(&baseReq, id, form)
									baseReq.UserAgent = h.nextUserAgent("b-" + id + "-" + form)
									ansBase, baseTE, baseWindow, baseLogsRaw, baseClocks := targetBase.sendBuiltWitnessed(t, baseReq)
									var basePairedGET *identifierObservedAnswer
									if strings.EqualFold(baseReq.Method, http.MethodHead) {
										basePairedGET = targetBase.sendPairedGETWitnessed(t, "B "+id+"/"+form, baseReq, ansBase, baseWindow, baseClocks)
									}
									if problem := identifierBaseAnswerProblem(spec, strings.EqualFold(baseReq.Method, http.MethodHead), ansBase.status, ansBase.body); problem != "" {
										t.Errorf("B %s %s (%s, class=%s): %s", baseReq.Method, baseReq.Path, form, spec.Class, problem)
									} else if ansBase.status >= http.StatusBadRequest {
										t.Logf("observed B/%s/%s refused as %d (not accepted/stored; noControl=%s)", id, form, ansBase.status, entry.NoControl)
									}
									identifierCheckBaseLinkBeforeHandler(t, "B "+id+" ("+form+")", headWant, ansBase)
									baseLogs, err := parseDispatchLogOutput([]byte(strings.Join(baseLogsRaw, "\n")))
									if err != nil {
										t.Errorf("B %s (%s): parse logs: %v", id, form, err)
									} else {
										assertWarningLogCount(t, "B", id, form, baseLogs, baseReq)
									}
									if baseReq.AfterBaseWrite != nil {
										baseReq.AfterBaseWrite(t, targetBase, ansBase)
									}
									h.compareWarningAnswer(t, compareWToB, id, form, baseReq, identifierObservedAnswer{Method: baseReq.Method, Status: ansBase.status, Header: ansBase.header, TransferEncoding: baseTE, Body: ansBase.body, Window: baseWindow, BuildCommit: targetBase.Health.Commit, BuiltCommit: targetBase.Input.DispatchCommit, PairedGET: basePairedGET, HeadVolatileTimestamps: baseReq.HeadVolatileTimestamps, Clocks: baseClocks, Sent: targetBase.sentRequest(baseReq, entry.Pattern)}, targetBase)
								}

							case formClassCompat:
								targetHead.openWindow(t, targetHead.Role+" before "+id+"/"+form)
								before := captureEffectSnapshot(t, context.Background(), targetHead.Pool, targetHead.Probes, req.ExtraTables)
								req.inventoryEffects = &identifierRequestEffectDelta{}
								h.presentFreshBrokerToken(&req, id, form)
								ansHead, headTE, winHead, logLines, headClocks := targetHead.sendBuiltWitnessed(t, req)
								after := captureEffectSnapshot(t, context.Background(), targetHead.Pool, targetHead.Probes, req.ExtraTables)
								if ansHead.status != spec.Compat.Status {
									t.Errorf("%s %s (%s, compat): status=%d, want %d", req.Method, req.Path, form, ansHead.status, spec.Compat.Status)
								}
								if strings.EqualFold(req.Method, http.MethodHead) {
									if len(ansHead.body) != 0 {
										t.Errorf("%s (%s, compat): HEAD response carried %d body bytes, want 0", id, form, len(ansHead.body))
									}
								} else if spec.Compat.Code != "" {
									rb, parseErr := parseRefusalBody(ansHead.body)
									if parseErr != nil {
										t.Errorf("%s (%s, compat): refusal body invalid: %v", id, form, parseErr)
									} else if rb.Code != spec.Compat.Code {
										t.Errorf("%s (%s, compat): code=%q, want %q", id, form, rb.Code, spec.Compat.Code)
									}
								}
								assertCompatEffectSnapshot(t, targetHead.Role+" "+id+"/"+form, before, after, *spec.Compat, req.IdempotencyKey)
								headPairedGET := targetHead.sendPairedGETWitnessed(t, targetHead.Role+" "+id+"/"+form, req, ansHead, winHead, headClocks)
								headObs := identifierObservedAnswer{Method: req.Method, Status: ansHead.status, Header: ansHead.header, TransferEncoding: headTE, Body: ansHead.body, Window: winHead, BuildCommit: targetHead.Health.Commit, BuiltCommit: targetHead.Input.DispatchCommit, PairedGET: headPairedGET, HeadVolatileTimestamps: req.HeadVolatileTimestamps, Clocks: headClocks, Sent: targetHead.sentRequest(req, entry.Pattern)}
								identifierLeakScan(t, id+"/"+form+"/compat", req, ansHead, logLines, req.SideTokens)

								if identifierRefusalBuildComparesWToB(inputs.Mode, spec.Class) && targetBase != nil {
									baseEnv := &identifierCaseEnv{Stack: targetBase, Project: idRefProjectKey, Form: form, Seq: env.Seq}
									baseReq := reg.Builder(t, baseEnv, entry, form)
									baseReq.inventoryEffects = &identifierRequestEffectDelta{}
									h.presentFreshBrokerToken(&baseReq, id, form)
									baseReq.UserAgent = h.nextUserAgent("b-" + id + "-" + form)
									ansBase, baseTE, winBase, _, baseClocks := targetBase.sendBuiltWitnessed(t, baseReq)
									basePairedGET := targetBase.sendPairedGETWitnessed(t, "B "+id+"/"+form, baseReq, ansBase, winBase, baseClocks)
									if ansBase.status != spec.Compat.Status {
										t.Errorf("B %s (%s, compat): status=%d, want %d", id, form, ansBase.status, spec.Compat.Status)
									}
									binder := newIdentifierIDBinder()
									targetBase.quiesce(t, "B before comparison "+id+"/"+form)
									targetHead.quiesce(t, targetHead.Role+" before comparison "+id+"/"+form)
									if req.AfterComparison != nil {
										cbLeft, cbRight := ansBase, ansHead
										if basePairedGET != nil && headPairedGET != nil {
											cbLeft = httpAnswer{status: basePairedGET.Status, header: basePairedGET.Header, body: basePairedGET.Body}
											cbRight = httpAnswer{status: headPairedGET.Status, header: headPairedGET.Header, body: headPairedGET.Body}
										}
										req.AfterComparison(t, &req, targetBase, targetHead, cbLeft, cbRight, binder)
									}
									bindWriteRecipientRows(&req, targetBase, targetHead, ansBase, ansHead, winBase, winHead, binder)
									bindFixtureTokenRows(t, targetBase, targetHead, binder)
									baseObs := identifierObservedAnswer{Method: baseReq.Method, Status: ansBase.status, Header: ansBase.header, TransferEncoding: baseTE, Body: ansBase.body, Window: winBase, BuildCommit: targetBase.Health.Commit, BuiltCommit: targetBase.Input.DispatchCommit, PairedGET: basePairedGET, HeadVolatileTimestamps: baseReq.HeadVolatileTimestamps, Clocks: baseClocks, Sent: targetBase.sentRequest(baseReq, entry.Pattern)}
									cmpRes := identifierRefusalBuildBToH(baseObs, headObs, baseReq, req, binder, h.effectConfig(t, req))
									if !cmpRes.Equal {
										t.Errorf("%s (%s, compat) B-to-H comparison failed:\n  %s", id, form, strings.Join(cmpRes.Differences, "\n  "))
									}
									h.compareWarningAnswer(t, compareWToB, id, form, baseReq, baseObs, targetBase)
								}
								if identifierRefusalBuildComparesWToHead(inputs.Mode, spec.Class) {
									targetHead.quiesce(t, targetHead.Role+" before W-to-"+targetHead.Input.Role+" comparison "+id+"/"+form)
									h.compareWarningAnswer(t, compareWToH, id, form, req, headObs, targetHead)
								}

							case formClassOrdinary, formClassLineEndings:
								req.inventoryEffects = &identifierRequestEffectDelta{}
								h.presentFreshBrokerToken(&req, id, form)
								ansHead, headTE, winHead, headLogsRaw, headClocks := targetHead.sendBuiltWitnessed(t, req)
								if spec.Class == formClassOrdinary && ansHead.status != spec.HeadStatus {
									t.Fatalf("%s (%s) on %s: status=%d, want %d", id, form, targetHead.Role, ansHead.status, spec.HeadStatus)
								}
								headLogs, err := parseDispatchLogOutput([]byte(strings.Join(headLogsRaw, "\n")))
								if err != nil {
									t.Errorf("%s (%s) parse %s logs: %v", id, form, targetHead.Role, err)
								} else if len(headLogs.Warnings) != 0 {
									t.Errorf("%s (%s) on %s: %s form emitted %d identifier warnings, want 0", id, form, targetHead.Role, form, len(headLogs.Warnings))
								}

								headPairedGET := targetHead.sendPairedGETWitnessed(t, targetHead.Role+" "+id+"/"+form, req, ansHead, winHead, headClocks)
								headObs := identifierObservedAnswer{Method: req.Method, Status: ansHead.status, Header: ansHead.header, TransferEncoding: headTE, Body: ansHead.body, Window: winHead, BuildCommit: targetHead.Health.Commit, BuiltCommit: targetHead.Input.DispatchCommit, PairedGET: headPairedGET, HeadVolatileTimestamps: req.HeadVolatileTimestamps, Clocks: headClocks, Sent: targetHead.sentRequest(req, entry.Pattern)}
								if identifierRefusalBuildComparesWToB(inputs.Mode, spec.Class) && targetBase != nil {
									baseEnv := &identifierCaseEnv{Stack: targetBase, Project: idRefProjectKey, Form: form, Seq: env.Seq}
									baseReq := reg.Builder(t, baseEnv, entry, form)
									baseReq.inventoryEffects = &identifierRequestEffectDelta{}
									h.presentFreshBrokerToken(&baseReq, id, form)
									baseReq.UserAgent = h.nextUserAgent("b-" + id + "-" + form)
									ansBase, baseTE, winBase, _, baseClocks := targetBase.sendBuiltWitnessed(t, baseReq)
									basePairedGET := targetBase.sendPairedGETWitnessed(t, "B "+id+"/"+form, baseReq, ansBase, winBase, baseClocks)
									if spec.Class == formClassOrdinary && ansBase.status != spec.WarningStatus {
										t.Errorf("B %s (%s): status=%d, want %d", id, form, ansBase.status, spec.WarningStatus)
									}

									binder := newIdentifierIDBinder()
									targetBase.quiesce(t, "B before comparison "+id+"/"+form)
									targetHead.quiesce(t, targetHead.Role+" before comparison "+id+"/"+form)
									if req.AfterComparison != nil {
										cbLeft, cbRight := ansBase, ansHead
										if basePairedGET != nil && headPairedGET != nil {
											cbLeft = httpAnswer{status: basePairedGET.Status, header: basePairedGET.Header, body: basePairedGET.Body}
											cbRight = httpAnswer{status: headPairedGET.Status, header: headPairedGET.Header, body: headPairedGET.Body}
										}
										req.AfterComparison(t, &req, targetBase, targetHead, cbLeft, cbRight, binder)
									}
									bindWriteRecipientRows(&req, targetBase, targetHead, ansBase, ansHead, winBase, winHead, binder)
									bindFixtureTokenRows(t, targetBase, targetHead, binder)
									baseObs := identifierObservedAnswer{Method: baseReq.Method, Status: ansBase.status, Header: ansBase.header, TransferEncoding: baseTE, Body: ansBase.body, Window: winBase, BuildCommit: targetBase.Health.Commit, BuiltCommit: targetBase.Input.DispatchCommit, PairedGET: basePairedGET, HeadVolatileTimestamps: baseReq.HeadVolatileTimestamps, Clocks: baseClocks, Sent: targetBase.sentRequest(baseReq, entry.Pattern)}
									cmpRes := identifierRefusalBuildBToH(baseObs, headObs, baseReq, req, binder, h.effectConfig(t, req))
									if !cmpRes.Equal {
										t.Errorf("%s (%s) B-to-H comparison failed:\n  %s", id, form, strings.Join(cmpRes.Differences, "\n  "))
									}
									h.compareWarningAnswer(t, compareWToB, id, form, baseReq, baseObs, targetBase)
								}
								if identifierRefusalBuildComparesWToHead(inputs.Mode, spec.Class) {
									targetHead.quiesce(t, targetHead.Role+" before W-to-"+targetHead.Input.Role+" comparison "+id+"/"+form)
									h.compareWarningAnswer(t, compareWToH, id, form, req, headObs, targetHead)
								}
							}

							h.Coverage.recordRefusal(id, spec.CanonicalForm)
							t.Logf("case refusal-build/%s/%s finished in %s (class=%s)", id, form, time.Since(caseStart).Round(time.Millisecond), spec.Class)
						})
					}
				})
			}
		})
	}

	// Pre-start the upgraded W->H (or W->P) DB on top-level t when any implemented family this run
	// holds requests it.
	for _, name := range familyOrder {
		fam := families[name]
		if fam.Implemented && fam.NeedsUpgradedDB && slices.Contains(fam.Modes, inputs.Mode) && inputs.holdsFamily(name, inv) {
			h.ensureUpgradedFromWarning(t)
			break
		}
	}

	// 3. Registered subtest families (legacy, whole-set, reads, upload-clients, keyed, etc.).
	for _, name := range familyOrder {
		fam := families[name]
		if !slices.Contains(fam.Modes, inputs.Mode) {
			continue
		}
		if !fam.Implemented || fam.Run == nil || !inputs.holdsFamily(fam.Name, inv) {
			continue
		}
		t.Run(fam.Name, func(t *testing.T) {
			identifierMemCase(t)
			identifierInventoryPhase(t, "family")
			fam.Run(t, h)
			r4NativeCompareHelperAnswers(t, h)
			// A family whose units span shards, reads or mixed-build, runs in each shard that holds
			// one of them, and its own unit counts in the one shard that holds it.
			if inputs.holds(identifierShardUnit{Kind: identifierUnitFamily, Name: fam.Name}) {
				h.Coverage.recordFamily(fam.Name)
			}
		})
	}

	// 4. inventory/every-entry-ran: requires every entry to have a builder with all required
	// control, compat, answeredBy, ordinary, lf and crlf forms registered, and each of those forms
	// this run holds executed (identifierEveryEntryRanRule).
	t.Run("inventory", func(t *testing.T) {
		t.Run("every-entry-ran", func(t *testing.T) {
			var unreachableEntries []string
			for _, entry := range rule.unreachable {
				if strings.TrimSpace(entry.NoControl) != "" {
					unreachableEntries = append(unreachableEntries, fmt.Sprintf("%s: %s", entry.ID, entry.NoControl))
				}
				identifierInventoryNotCompared("inventory/"+entry.ID, "unreachable-entry", entry.NoControl)
			}
			for _, entry := range rule.missingBuilders {
				identifierInventoryNotCompared("inventory/"+entry.ID, "not-built-at-head", "no registered builder")
			}
			for _, u := range rule.missingForms {
				identifierInventoryNotCompared("inventory/"+u.Name+"/"+u.Form, "not-built-at-head", "required form not registered")
			}
			for _, name := range rule.unimplementedFamilies {
				identifierInventoryNotCompared("family/"+name, "not-built-at-head", "family not implemented")
			}

			var unrunWarning, unrunRefusal []string
			for _, u := range rule.required {
				if u.Kind != identifierUnitEntry || !inputs.holds(u) || h.Coverage.ran(u) {
					continue
				}
				switch u.Phase {
				case identifierPhaseWarning:
					unrunWarning = append(unrunWarning, u.Name+"/"+u.Form)
					identifierInventoryNotCompared("warning-build/"+u.Name+"/"+u.Form, "did-not-run", "required form did not run in warning-build")
				case identifierPhaseNotApplicable:
					unrunWarning = append(unrunWarning, u.Name+"/"+u.Form+"(not-applicable)")
					identifierInventoryNotCompared("warning-build/not-applicable/"+u.Name+"/"+u.Form, "did-not-run", "required form did not run in warning-build")
				case identifierPhaseRefusal:
					unrunRefusal = append(unrunRefusal, u.Name+"/"+u.Form)
					identifierInventoryNotCompared("refusal-build/"+u.Name+"/"+u.Form, "did-not-run", "required form did not run in refusal-build")
				}
			}

			if inputs.Mode != idRefModeWarningOnly && identifierInventoryEnabled() {
				if only := h.warningOnlyForms(); len(only) > 0 {
					for _, key := range only {
						identifierInventoryNotCompared("warning-build/"+key, "ran-only-in-warning-build", "no refusal-build case compared this form's W answer")
					}
					t.Logf("%d warning-build forms have no refusal-build case, so their W answers were compared with no other build: %s", len(only), strings.Join(only, ", "))
				}
			}

			for _, failure := range rule.staticFailures() {
				t.Error(failure)
			}
			if len(unrunWarning) > 0 {
				t.Errorf("%d required forms did not run in warning-build (first 20): %s", len(unrunWarning), strings.Join(unrunWarning[:min(20, len(unrunWarning))], ", "))
			}
			if len(unrunRefusal) > 0 {
				t.Errorf("%d required forms did not run in refusal-build (first 20): %s", len(unrunRefusal), strings.Join(unrunRefusal[:min(20, len(unrunRefusal))], ", "))
			}
			if len(unreachableEntries) > 0 {
				t.Logf("%d unreachable inventory entries recorded with noControl evidence (not skipped):\n  %s",
					len(unreachableEntries), strings.Join(unreachableEntries, "\n  "))
			}
		})
	})
}

// identifierEntryRule is what inventory/every-entry-ran requires of the registry and the inventory
// in one mode: its static findings and, in inventory order, every unit a run of that mode must
// run. TestIdentifierRefusalsLive checks the units it holds against its own coverage, and
// TestIdentifierRefusalsShardUnion checks every unit against the union of the shards' records.
type identifierEntryRule struct {
	unreachable           []identifierInventoryEntry
	missingBuilders       []identifierInventoryEntry
	missingForms          []identifierShardUnit
	keyMismatches         []string
	orphanBuilders        []string
	unimplementedFamilies []string
	required              []identifierShardUnit
	routes                map[string]identifierShardRoute
}

func identifierEveryEntryRanRule(mode string, inv identifierInventoryFile, builders map[string]registeredEntryBuilder, formSpecs map[string]map[string]identifierFormSpec, familyOrder []string, families map[string]identifierFamilyHook, r4Cases []r4Case) identifierEntryRule {
	rule := identifierEntryRule{routes: map[string]identifierShardRoute{}}
	refuses := mode != idRefModeWarningOnly
	inInventory := make(map[string]bool, len(inv.Entries))
	for _, entry := range inv.Entries {
		inInventory[entry.ID] = true
		reg, hasBuilder := builders[entry.ID]
		if entry.Unreachable {
			if hasBuilder {
				rule.orphanBuilders = append(rule.orphanBuilders, fmt.Sprintf("%s is marked unreachable (%s) and must not register a builder", entry.ID, entry.NoControl))
			}
			rule.unreachable = append(rule.unreachable, entry)
			continue
		}
		if !hasBuilder {
			rule.missingBuilders = append(rule.missingBuilders, entry)
			continue
		}
		if reg.Key != entry.key() {
			rule.keyMismatches = append(rule.keyMismatches, fmt.Sprintf("%s: builder key=%+v inventory key=%+v", entry.ID, reg.Key, entry.key()))
		}
		rule.routes[entry.ID] = identifierShardRoute{Method: entry.Method, Pattern: entry.Pattern, Field: entry.Field, Branch: entry.Branch}
		registeredCanonical := map[string]bool{}
		for _, spec := range formSpecs[entry.ID] {
			registeredCanonical[spec.CanonicalForm] = true
		}
		warningPhase := identifierPhaseWarning
		if entry.warningBuildMode() != "reads" {
			warningPhase = identifierPhaseNotApplicable
		}
		for _, reqForm := range requiredFormsForEntry(entry) {
			if !registeredCanonical[reqForm] {
				rule.missingForms = append(rule.missingForms, identifierShardUnit{Kind: identifierUnitEntry, Name: entry.ID, Form: reqForm})
			}
			rule.required = append(rule.required, identifierShardUnit{Kind: identifierUnitEntry, Phase: warningPhase, Name: entry.ID, Form: reqForm})
			if refuses {
				rule.required = append(rule.required, identifierShardUnit{Kind: identifierUnitEntry, Phase: identifierPhaseRefusal, Name: entry.ID, Form: reqForm})
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(builders)) {
		if !inInventory[id] {
			reg := builders[id]
			rule.orphanBuilders = append(rule.orphanBuilders, fmt.Sprintf("%s (%s %s field=%s branch=%s)", id, reg.Key.Method, reg.Key.Pattern, reg.Key.Field, reg.Key.Branch))
		}
	}
	for _, name := range familyOrder {
		fam := families[name]
		if !slices.Contains(fam.Modes, mode) {
			continue
		}
		if !fam.Implemented {
			rule.unimplementedFamilies = append(rule.unimplementedFamilies, fam.Name)
			continue
		}
		if fam.Run == nil {
			continue
		}
		if fam.Name == identifierReadsFamily {
			for _, entry := range inv.Entries {
				if actRowIsReadEntry(entry) {
					rule.required = append(rule.required, identifierShardUnit{Kind: identifierUnitRead, Name: entry.ID})
				}
			}
		}
		if fam.Name == famMiscMixedBuildFamily {
			for _, entry := range inv.Entries {
				if famMiscIsMixedEntry(entry) {
					rule.required = append(rule.required, identifierShardUnit{Kind: identifierUnitMixed, Name: entry.ID})
				}
			}
		}
		if fam.Name != identifierR4Family {
			rule.required = append(rule.required, identifierShardUnit{Kind: identifierUnitFamily, Name: fam.Name})
			continue
		}
		for _, c := range r4Cases {
			rule.required = append(rule.required, identifierShardUnit{Kind: identifierUnitR4, Name: c.Name, PRow: c.PRow})
		}
	}
	return rule
}

// staticFailures are the findings of inventory/every-entry-ran that no run changes, worded as the
// single-process run reports them.
func (r *identifierEntryRule) staticFailures() []string {
	var out []string
	if n := len(r.missingBuilders); n > 0 {
		named := make([]string, 0, min(20, n))
		for _, e := range r.missingBuilders[:min(20, n)] {
			named = append(named, fmt.Sprintf("%s (%s %s field=%s branch=%s)", e.ID, e.Method, e.Pattern, e.Field, e.Branch))
		}
		out = append(out, fmt.Sprintf("%d inventory entries lack a registered builder (first 20): %s", n, strings.Join(named, "; ")))
	}
	if n := len(r.missingForms); n > 0 {
		named := make([]string, 0, min(20, n))
		for _, u := range r.missingForms[:min(20, n)] {
			named = append(named, u.Name+"/"+u.Form)
		}
		out = append(out, fmt.Sprintf("%d required inventory forms are not registered (first 20): %s", n, strings.Join(named, ", ")))
	}
	if len(r.keyMismatches) > 0 {
		out = append(out, fmt.Sprintf("%d builders disagree with inventory key: %s", len(r.keyMismatches), strings.Join(r.keyMismatches, "; ")))
	}
	if len(r.orphanBuilders) > 0 {
		out = append(out, fmt.Sprintf("%d registered builders have no inventory entry: %s", len(r.orphanBuilders), strings.Join(r.orphanBuilders, "; ")))
	}
	if len(r.unimplementedFamilies) > 0 {
		out = append(out, fmt.Sprintf("%d required subtest families are not yet implemented: %s", len(r.unimplementedFamilies), strings.Join(r.unimplementedFamilies, ", ")))
	}
	var noReason []string
	for _, e := range r.unreachable {
		if strings.TrimSpace(e.NoControl) == "" {
			noReason = append(noReason, e.ID)
		}
	}
	if len(noReason) > 0 {
		out = append(out, fmt.Sprintf("%d unreachable inventory entries lack noControl evidence: %s", len(noReason), strings.Join(noReason, ", ")))
	}
	return out
}

func assertWarningLogCount(t *testing.T, role, id, form string, logs parsedDispatchLogs, req identifierBuiltRequest) {
	t.Helper()
	if req.ExpectWarning {
		if len(logs.Warnings) != 1 {
			t.Errorf("%s %s (%s): got %d identifier warnings, want 1", role, id, form, len(logs.Warnings))
			return
		}
		warn := logs.Warnings[0]
		if req.ExpectedWarningRoute != "" && warn.Route != req.ExpectedWarningRoute {
			t.Errorf("%s %s (%s): warning route=%q, want %q", role, id, form, warn.Route, req.ExpectedWarningRoute)
		}
		if req.ExpectedWarningField != "" && warn.Field != req.ExpectedWarningField {
			t.Errorf("%s %s (%s): warning field=%q, want %q", role, id, form, warn.Field, req.ExpectedWarningField)
		}
		if findings := scanDispatchLogLines([]string{warn.Raw}, identifierLeakScanConfig{CaseID: id + "/" + form, Tokens: req.SideTokens}); len(findings) != 0 {
			t.Errorf("%s warning line leaked identifier: %s", role, formatLeakFindingsSummary(findings))
		}
	} else if len(logs.Warnings) != 0 {
		t.Errorf("%s %s (%s): expected 0 identifier warnings, got %d", role, id, form, len(logs.Warnings))
	}
}

func assertCompatEffectSnapshot(t *testing.T, label string, before, after identifierEffectSnapshot, compat identifierInventoryCompat, idempotencyKey string) {
	t.Helper()
	allowedTables := map[string]bool{}
	allowedProbes := map[string]bool{}
	for _, eff := range compat.Effects {
		switch {
		case strings.HasPrefix(eff, "events:"):
			allowedTables["events"] = true
			allowedProbes["nats_stream_head"] = true
		case eff == "tuples":
			allowedTables["graph_tuples"] = true
			allowedTables["graph_nodes"] = true
		case eff == "blobs":
			allowedProbes["blob_writes"] = true
		case strings.HasPrefix(eff, "github:"):
			allowedProbes["github_requests"] = true
		case strings.HasPrefix(eff, "listener:"):
			allowedProbes["listener_requests"] = true
			allowedProbes["listener_sends"] = true
		case strings.HasPrefix(eff, "broker:"):
			allowedProbes["broker_relays"] = true
		case eff == "stream:stop":
			allowedProbes["agent_stream_stops"] = true
		case eff == "request_keys":
			allowedTables["request_keys"] = true
			allowedTables["request_key_steps"] = true
			allowedTables["message_send_request_keys"] = true
		default:
			allowedTables[eff] = true
		}
	}
	if idempotencyKey != "" && compat.KeyStoresAnswer {
		allowedTables["request_keys"] = true
		if after.Counts["request_keys"] <= before.Counts["request_keys"] {
			t.Errorf("%s: compat keyStoresAnswer=true with Idempotency-Key expected request_keys row stored (before=%d after=%d)",
				label, before.Counts["request_keys"], after.Counts["request_keys"])
		}
	}
	diffs := identifierSnapshotTableDiffs(before, after, allowedTables)
	diffs = append(diffs, identifierSnapshotProbeDiffs(before, after, allowedProbes)...)
	if len(diffs) > 0 {
		t.Errorf("%s: compat form caused disallowed side effects:\n  %s", label, strings.Join(diffs, "\n  "))
	}
}

// inventoryFieldWord is the field name a refusal message names: the inventory's leaf after its
// last element step, so external_links[].url names url and items[].actor.id names actor.id.
func inventoryFieldWord(field string) string {
	w := strings.TrimPrefix(field, "?")
	w = strings.TrimPrefix(w, "form:")
	w = strings.TrimPrefix(w, "path:")
	w = strings.TrimSuffix(w, "[]")
	if i := strings.LastIndex(w, "[]."); i >= 0 {
		w = w[i+len("[]."):]
	}
	return w
}

// identifierHeadRefusalWords is what a lone-CR refusal says after the field it names
// (newLoneCRFieldError, api/line_feeds.go:44-46).
const identifierHeadRefusalWords = " holds a lone carriage return; remove the lone carriage return"

// identifierRefusalFieldNames are the inventory fields whose lone-CR refusal names a field other
// than inventoryFieldWord's: a multipart upload's actor is refused as the body actor it is read as
// (loneCRActorIDRefusal, api/line_feeds.go:73), and an external link's URL by its dotted path
// (api/line_feeds.go:121).
var identifierRefusalFieldNames = map[string]string{
	"?actor":               "actor.id",
	"form:actor":           "actor.id",
	"external_links[].url": "external_links.url",
}

// identifierHeadRefusal is the whole answer the head gives a request it refuses for a lone CR
// before any write, on the route Route names. Header holds every header but Content-Length and
// Date, which identifierHeadRefusalDiffs checks by rule. LinkErr is why no /api/v1 Link is derived
// for the request, whose Link then fails the check, naming it; BodyErr is why no body is derived,
// whose body then fails the check, naming it.
type identifierHeadRefusal struct {
	Route   string
	Status  int
	Body    []byte
	Header  http.Header
	LinkErr error
	BodyErr error
}

// identifierChangedRoute is the one route whose own layer adds "changed":[] as the last member of
// each refusal that carries no changed (api's addChangedToRefusals, which routeHandler mounts on
// statusChangeRoute alone).
var identifierChangedRoute = sync.OnceValues(func() (string, error) {
	return identifierAPIStringConstant("statusChangeRoute")
})

// identifierV2PatchStatusChange is the status-change form of PATCH /api/v2/issues/{key}, the
// inventory's branch for it: its refusals are written by the status change and its keyed layer
// (writeStatusChangeRefusal, refuseStatusChangeKey), which add "changed":[] as that route's
// declared refusal shapes say (route_api_v2_issues_{key}+patch.go, statusChangeRefusal).
var identifierV2PatchStatusChange = struct{ route, branch string }{"PATCH /api/v2/issues/{key}", "status-change"}

// identifierExpectedHeadRefusal is the head's refusal of method on path, a path of the inventory
// route pattern, for the lone CR in field, sent in the inventory branch: the field's refusal
// (newLoneCRFieldError) in the body every refusal writes (errorBody, api/server.go:3510-3542 at B,
// :3525-3557 at H, which json.Encoder ends with a line feed), with "changed":[] as its last member
// on the one route whose own layer adds it to each refusal (identifierChangedRoute) and on the
// status-change form of the v2 issue patch (identifierV2PatchStatusChange), under the headers the
// route's chain sets on it: the JSON type, the Vary on Accept-Encoding that compression adds
// before the Vary on Dispatch-Trees (api/server.go:1540,1730), nosniff
// (api/response_compression.go:23), and the version's: /api/v2's service-desc Link
// (routes/service_desc.go), or /api/v1's Deprecation (routes/router.go:1737 at B, :1745 at H) and
// the Link of the successor routes declares for the route (identifierV1RefusalLink). Where the
// request's personal token resolved, tokenExpires is that token's expiry, which the limited-token
// gate names before any layer behind it answers (nameTokenExpiry, api/server.go:2826 at B d00d0711,
// :2743 at H, outside every layer that refuses a lone CR, :1635 at both), so the refusal carries it
// as Dispatch-Token-Expires; it is empty for every other request, whose refusal carries none.
func identifierExpectedHeadRefusal(method, pattern, branch, path string, status int, code, field, tokenExpires string, routes identifierV1Routes) identifierHeadRefusal {
	name, renamed := identifierRefusalFieldNames[field]
	if !renamed {
		name = inventoryFieldWord(field)
	}
	message := name + identifierHeadRefusalWords
	changedRoute, routeErr := identifierChangedRoute()
	routeName := method + " " + pattern
	var body bytes.Buffer
	if routeErr == nil && (routeName == changedRoute || routeName == identifierV2PatchStatusChange.route && branch == identifierV2PatchStatusChange.branch) {
		_ = json.NewEncoder(&body).Encode(struct {
			Code    string   `json:"code"`
			Error   string   `json:"error"`
			Changed []string `json:"changed"`
		}{code, message, []string{}})
	} else {
		_ = json.NewEncoder(&body).Encode(struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}{code, message})
	}
	want := identifierHeadRefusal{Route: routeName, Status: status, Body: body.Bytes(), BodyErr: routeErr, Header: http.Header{
		"Content-Type":           {"application/json"},
		"Link":                   {wtobLinkV2ServiceDesc},
		"Vary":                   slices.Clone(wtobVaryLines),
		"X-Content-Type-Options": {"nosniff"},
	}}
	if tokenExpires != "" {
		want.Header.Set(identifierTokenExpiresHeader, tokenExpires)
	}
	if strings.HasPrefix(pattern, "/api/v1/") {
		want.Header.Set("Deprecation", wtobDeprecation)
		want.Header.Del("Link")
		route, declared := routes[want.Route]
		if !declared {
			want.LinkErr = fmt.Errorf("no route file or row of package api declares %s", want.Route)
		} else if link, err := identifierV1RefusalLink(route, path); err != nil {
			want.LinkErr = err
		} else {
			want.Header.Set("Link", link)
		}
	}
	return want
}

// identifierExpectedHeadRefusalOn is identifierExpectedHeadRefusal under the successors the route
// files of the tree the harness runs declare, for sent as stack is sent it: the expiry the gate
// names is that of the personal token sent presents there (famKeyedBuiltAuthorization), as
// stack's own database holds its row (identifierGateTokenExpiry).
func identifierExpectedHeadRefusalOn(t *testing.T, stack *identifierRoleStack, sent identifierBuiltRequest, method, pattern, branch, path string, status int, code, field string) identifierHeadRefusal {
	t.Helper()
	routes, err := identifierTreeV1Routes()
	if err != nil {
		t.Fatalf("read the /api/v1 routes' successors from %s: %v", identifierAPIDir, err)
	}
	return identifierExpectedHeadRefusal(method, pattern, branch, path, status, code, field, stack.gateTokenExpiry(t, famKeyedBuiltAuthorization(stack, sent)), routes)
}

// identifierV1Route is one /api/v1 route and the successor its declaration names, read as data
// (successorIs, deletedFor and whenNone, api/routes_versions.go:34-56): Next and NextPattern
// are the successor's method and version-free pattern, Next empty for a route that names none;
// Query is the successor's query template, Bindings its path bindings, and None the list a
// successful answer that resolved no value links, which no refusal reads.
type identifierV1Route struct {
	File, Method, Pattern          string
	Next, NextPattern, Query, None string
	Bindings                       map[string]string
}

// identifierV1Routes is each /api/v1 route by "<method> <pattern>".
type identifierV1Routes map[string]identifierV1Route

// identifierAPIDir is package api in the tree the harness runs.
const identifierAPIDir = "../../internal/dispatch/api"

// identifierTreeV1Routes is every /api/v1 route the route files and row files of identifierAPIDir
// declare, with its successor.
var identifierTreeV1Routes = sync.OnceValues(func() (identifierV1Routes, error) {
	names, err := filepath.Glob(filepath.Join(identifierAPIDir, "route_api_v[12]*.go"))
	if err != nil {
		return nil, err
	}
	src := map[string][]byte{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		if src[filepath.Base(name)], err = os.ReadFile(name); err != nil {
			return nil, err
		}
	}
	if len(src) == 0 {
		return nil, fmt.Errorf("no route file under %s", identifierAPIDir)
	}
	return identifierParseV1Routes(src, identifierAPIStringConstant, func(route string) bool { return fieldRowAwaitingV2[route] })
})

// identifierAPIStringConstant is the value of package api's string constant name.
func identifierAPIStringConstant(name string) (string, error) {
	names, err := filepath.Glob(filepath.Join(identifierAPIDir, "*.go"))
	if err != nil {
		return "", err
	}
	for _, path := range names {
		src, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		if strings.HasSuffix(path, "_test.go") || !bytes.Contains(src, []byte(name)) {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
		if err != nil {
			return "", err
		}
		for _, decl := range file.Decls {
			gen, isGen := decl.(*ast.GenDecl)
			if !isGen || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				values := spec.(*ast.ValueSpec)
				for i, id := range values.Names {
					if id.Name != name {
						continue
					}
					if i < len(values.Values) {
						if lit, isLit := values.Values[i].(*ast.BasicLit); isLit && lit.Kind == token.STRING {
							return strconv.Unquote(lit.Value)
						}
					}
					return "", fmt.Errorf("constant %s in %s is no string literal", name, filepath.Base(path))
				}
			}
		}
	}
	return "", fmt.Errorf("package api declares no constant %s", name)
}

// identifierParseV1Routes reads each /api/v1 route, and the successor it names, from src, package
// api's route files and row files by file name: a route file's declareRoute with its Successor, or
// for a test hook its own /api/v2/_test path, and a row file's declareRow served at both versions,
// whose successor is the row itself (testHookRoutes and mountRow, api/routes_versions.go:333-361).
// A value of a field it reads in a shape it does not know fails, naming the file, as does a route
// file that names no successor and is no test hook or route awaitsV2 holds: a guessed successor
// would hold the head to another route's Link. constant resolves a package-level string constant a
// declaration names.
func identifierParseV1Routes(src map[string][]byte, constant func(name string) (string, error), awaitsV2 func(route string) bool) (identifierV1Routes, error) {
	routes := identifierV1Routes{}
	var errs []error
	fset := token.NewFileSet()
	for _, name := range slices.Sorted(maps.Keys(src)) {
		file, err := parser.ParseFile(fset, name, src[name], parser.SkipObjectResolution)
		if err == nil {
			var route identifierV1Route
			var served bool
			route, served, err = identifierV1RouteOf(file, constant, awaitsV2)
			if key := route.Method + " " + route.Pattern; err == nil && served {
				if earlier, taken := routes[key]; taken {
					err = fmt.Errorf("declares %s, which %s declares too", key, earlier.File)
				} else {
					route.File = name
					routes[key] = route
				}
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return routes, errors.Join(errs...)
}

// identifierV1RouteOf is the /api/v1 route file declares, and false for a row /api/v2 alone serves.
func identifierV1RouteOf(file *ast.File, constant func(string) (string, error), awaitsV2 func(string) bool) (identifierV1Route, bool, error) {
	var calls []*ast.CallExpr
	for _, decl := range file.Decls {
		gen, isGen := decl.(*ast.GenDecl)
		if !isGen || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			for _, value := range spec.(*ast.ValueSpec).Values {
				if call, isCall := value.(*ast.CallExpr); isCall && (identifierIsIdent(call.Fun, "declareRoute") || identifierIsIdent(call.Fun, "declareRow")) {
					calls = append(calls, call)
				}
			}
		}
	}
	if len(calls) != 1 || len(calls[0].Args) != 1 {
		return identifierV1Route{}, false, fmt.Errorf("holds %d route declarations, want one of one argument", len(calls))
	}
	call := calls[0]
	if identifierIsIdent(call.Fun, "declareRoute") {
		lit, isLit := call.Args[0].(*ast.CompositeLit)
		if !isLit || !identifierIsIdent(lit.Type, "routeDecl") {
			return identifierV1Route{}, false, fmt.Errorf("declares %s, which is no routeDecl literal", identifierExprText(call.Args[0]))
		}
		return identifierRouteDeclOf(lit, constant, awaitsV2)
	}
	fn, isFunc := call.Args[0].(*ast.FuncLit)
	if !isFunc {
		return identifierV1Route{}, false, fmt.Errorf("declares a row by %s, which is no function literal", identifierExprText(call.Args[0]))
	}
	var returns []*ast.ReturnStmt
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			returns = append(returns, n)
		}
		return true
	})
	var row *ast.CompositeLit
	if len(returns) == 1 && len(returns[0].Results) == 1 {
		row, _ = returns[0].Results[0].(*ast.CompositeLit)
	}
	if row == nil || !identifierIsIdent(row.Type, "routeRow") {
		return identifierV1Route{}, false, fmt.Errorf("declares a row whose function returns %d times, want one routeRow literal", len(returns))
	}
	fields, err := identifierLitFields(row)
	if err != nil {
		return identifierV1Route{}, false, err
	}
	if versions, set := fields["Versions"]; set {
		if identifierIsIdent(versions, "onlyV2") {
			return identifierV1Route{}, false, nil
		}
		return identifierV1Route{}, false, fmt.Errorf("serves a row at Versions %s, which this reader does not know", identifierExprText(versions))
	}
	method, err := identifierDeclMethod(fields["Method"])
	if err != nil {
		return identifierV1Route{}, false, err
	}
	pattern, err := identifierDeclString(fields["Pattern"], constant)
	if err != nil {
		return identifierV1Route{}, false, err
	}
	return identifierV1Route{Method: method, Pattern: "/api/v1" + pattern, Next: method, NextPattern: pattern}, true, nil
}

// identifierRouteDeclOf is the /api/v1 route a route file's routeDecl literal declares. A test
// hook's successor is its /api/v2/_test path, the hook's path without /api/v1 and its /_test
// segment under /_test (testHookV2Pattern, api/routes_versions.go:58-62).
func identifierRouteDeclOf(lit *ast.CompositeLit, constant func(string) (string, error), awaitsV2 func(string) bool) (identifierV1Route, bool, error) {
	fields, err := identifierLitFields(lit)
	if err != nil {
		return identifierV1Route{}, false, err
	}
	method, err := identifierDeclMethod(fields["Method"])
	if err != nil {
		return identifierV1Route{}, false, err
	}
	pattern, err := identifierDeclString(fields["Pattern"], constant)
	if err != nil {
		return identifierV1Route{}, false, err
	}
	if !strings.HasPrefix(pattern, "/api/v1") {
		return identifierV1Route{}, false, fmt.Errorf("declares %s %s, which is no /api/v1 route", method, pattern)
	}
	route := identifierV1Route{Method: method, Pattern: pattern}
	hook := false
	if value, set := fields["TestHook"]; set {
		if !identifierIsIdent(value, "true") && !identifierIsIdent(value, "false") {
			return route, false, fmt.Errorf("states TestHook %s, which is no bool literal", identifierExprText(value))
		}
		hook = identifierIsIdent(value, "true")
	}
	next, named := fields["Successor"]
	switch {
	case hook && named:
		return route, false, fmt.Errorf("is a test hook that names the successor %s, which its /api/v2/_test path replaces", identifierExprText(next))
	case hook:
		route.Next, route.NextPattern = method, "/_test"+strings.Replace(strings.TrimPrefix(pattern, "/api/v1"), "/_test", "", 1)
	case named:
		err = identifierSuccessorOf(next, constant, &route)
	case !awaitsV2(method + " " + pattern):
		err = fmt.Errorf("declares %s %s, which names no successor and is no test hook or route that awaits its /api/v2 route", method, pattern)
	}
	return route, true, err
}

// identifierSuccessorOf reads expr, a routeDecl's Successor, into route.
func identifierSuccessorOf(expr ast.Expr, constant func(string) (string, error), route *identifierV1Route) error {
	unknown := fmt.Errorf("names the successor %s, a shape this reader does not know", identifierExprText(expr))
	call, isCall := expr.(*ast.CallExpr)
	if !isCall {
		return unknown
	}
	if sel, chained := call.Fun.(*ast.SelectorExpr); chained {
		if sel.Sel.Name != "whenNone" || len(call.Args) != 1 || route.None != "" {
			return unknown
		}
		none, err := identifierDeclString(call.Args[0], constant)
		if err != nil {
			return err
		}
		route.None = none
		return identifierSuccessorOf(sel.X, constant, route)
	}
	if !identifierIsIdent(call.Fun, "successorIs") && !identifierIsIdent(call.Fun, "deletedFor") || len(call.Args) < 2 {
		return unknown
	}
	method, err := identifierDeclMethod(call.Args[0])
	if err != nil {
		return err
	}
	target, err := identifierDeclString(call.Args[1], constant)
	if err != nil {
		return err
	}
	route.Next = method
	route.NextPattern, route.Query, _ = strings.Cut(target, "?")
	for _, arg := range call.Args[2:] {
		binding, err := identifierDeclString(arg, constant)
		if err != nil {
			return err
		}
		name, value, bound := strings.Cut(binding, "=")
		if !bound || name == "" {
			return fmt.Errorf("names the successor binding %q, which is no <wildcard>=<value>", binding)
		}
		if route.Bindings == nil {
			route.Bindings = map[string]string{}
		}
		route.Bindings[name] = value
	}
	return nil
}

// identifierLitFields is each field of lit by its name.
func identifierLitFields(lit *ast.CompositeLit) (map[string]ast.Expr, error) {
	fields := map[string]ast.Expr{}
	for _, elt := range lit.Elts {
		kv, keyed := elt.(*ast.KeyValueExpr)
		if !keyed {
			return nil, fmt.Errorf("holds the unkeyed field %s", identifierExprText(elt))
		}
		key, named := kv.Key.(*ast.Ident)
		if !named {
			return nil, fmt.Errorf("holds the field %s", identifierExprText(kv.Key))
		}
		fields[key.Name] = kv.Value
	}
	return fields, nil
}

// identifierDeclMethod is the method an http.Method constant names.
func identifierDeclMethod(expr ast.Expr) (string, error) {
	if sel, isSel := expr.(*ast.SelectorExpr); isSel && identifierIsIdent(sel.X, "http") {
		if method, known := strings.CutPrefix(sel.Sel.Name, "Method"); known && method != "" {
			return strings.ToUpper(method), nil
		}
	}
	return "", fmt.Errorf("states the method %s, which is no http.Method constant", identifierExprText(expr))
}

// identifierDeclString is the string a literal or a package constant states.
func identifierDeclString(expr ast.Expr, constant func(string) (string, error)) (string, error) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			return strconv.Unquote(e.Value)
		}
	case *ast.Ident:
		return constant(e.Name)
	}
	return "", fmt.Errorf("states %s, which is no string literal or constant", identifierExprText(expr))
}

func identifierIsIdent(expr ast.Expr, name string) bool {
	id, isIdent := expr.(*ast.Ident)
	return isIdent && id.Name == name
}

func identifierExprText(expr ast.Expr) string {
	if expr == nil {
		return "nothing"
	}
	return types.ExprString(expr)
}

// identifierV1RefusalLink is the Link of the head's refusal of route on path, or why none is
// derived. The rule is the spec's, not a copy of the server's: the spec's Design (its
// api/v1_successor.go item) says that on a refusal, "if filling the successor `Link` would use a
// path or query value that holds a lone CR, return that route's existing unfilled successor
// `Link`", checking "each raw value before escaping", and to keep "every unaffected refusal Link"
// unchanged; the Verification document's R4 producer and replay cases assert a v1 follower
// refusal's "existing unfilled successor Link" where the session path value holds a lone CR,
// while "Clean, CRLF and literal-backslash-`r` controls retain B's filled Link". So a route that
// names no successor links GET /api/v2; a lone CR in a value the fill would use gives the unfilled
// Link, which names the successor's route in its title as B's does; and otherwise the declared
// successor is filled from the request's path and query values. The routes
// identifierRefusedBeforeHandler names take the unfilled Link too; any other fill that needs a
// value the request does not carry is one the rule does not say, so no Link is derived for it.
func identifierV1RefusalLink(route identifierV1Route, path string) (string, error) {
	if route.Next == "" {
		return wtobLinkV1Index, nil
	}
	rawPath, rawQuery, _ := strings.Cut(path, "?")
	query, _ := url.ParseQuery(rawQuery)
	carried := map[string]string{}
	segments := strings.Split(rawPath, "/")
	for i, segment := range strings.Split(route.Pattern, "/") {
		name, wildcard := strings.CutPrefix(segment, "{")
		if !wildcard || i >= len(segments) {
			continue
		}
		name = strings.TrimSuffix(name, "}")
		raw := segments[i]
		if rest, isRest := strings.CutSuffix(name, "..."); isRest {
			name, raw = rest, strings.Join(segments[i:], "/")
		}
		value, err := url.PathUnescape(raw)
		if err != nil {
			value = raw
		}
		carried[name] = value
	}
	var link strings.Builder
	var loneCR bool
	var needs []string
	handlerNeeds := 0
	put := func(name, value, from string, inQuery bool) {
		switch {
		case r4StringHoldsLoneCR(value):
			loneCR = true
		case value == "":
			needs = append(needs, fmt.Sprintf("the %s value {%s}, which the request does not carry", from, name))
		case inQuery:
			link.WriteString(url.QueryEscape(value))
		default:
			link.WriteString(url.PathEscape(value))
		}
	}
	fill := func(template string, each func(name string)) {
		for {
			text, rest, found := strings.Cut(template, "{")
			link.WriteString(text)
			if !found {
				return
			}
			name, after, _ := strings.Cut(rest, "}")
			each(name)
			template = after
		}
	}
	fromRequest := func(inQuery bool) func(string) {
		return func(name string) {
			if value, ok := carried[name]; ok {
				put(name, value, "path", inQuery)
			} else {
				put(name, query.Get(name), "query", inQuery)
			}
		}
	}
	link.WriteString("</api/v2")
	fill(route.NextPattern, func(name string) {
		if binding, bound := route.Bindings[name]; bound {
			fill(binding, fromRequest(false))
		} else if value, ok := carried[name]; ok {
			put(name, value, "path", false)
		} else {
			needs = append(needs, fmt.Sprintf("{%s}, a value only its handler resolves", name))
			handlerNeeds++
		}
	})
	if route.Query != "" {
		link.WriteByte('?')
		fill(route.Query, fromRequest(true))
	}
	link.WriteString(`>; rel="successor-version"`)
	unfilled := wtobLinkV1Index + `; title="` + route.Next + " /api/v2" + route.NextPattern + `"`
	switch {
	case loneCR:
		return unfilled, nil
	case len(needs) > 0 && len(needs) == handlerNeeds && identifierRefusedBeforeHandler[route.Method+" "+route.Pattern]:
		return unfilled, nil
	case len(needs) > 0:
		return "", fmt.Errorf("%s %s names the successor %s /api/v2%s, whose Link needs %s; the spec's rule fills a refusal's Link from the request's own values alone",
			route.Method, route.Pattern, route.Next, route.NextPattern, strings.Join(needs, " and "))
	}
	return link.String(), nil
}

// identifierRefusedBeforeHandler are the /api/v1 routes, by name, whose lone-CR refusal carries the
// route's existing unfilled successor Link though no value of the request holds a lone CR: each
// successor needs a value only the route's handler resolves (the artifact's id from its slug, the
// block's issue key), and the handler resolves it only after the refusal has answered, so B's own
// refusal on these routes links the unfilled successor too. Every other route whose successor
// needs a value the request does not carry still derives no Link.
var identifierRefusedBeforeHandler = map[string]bool{
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":      true,
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":   true,
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits":    true,
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions": true,
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":    true,
}

// identifierBaseLinkBeforeHandler judges B's answer to the form H refused under want, on a route
// identifierRefusedBeforeHandler names: where B refuses the form too, both refusals answer before
// the handler resolves the successor's value, so B's Link must be H's, and failure says how it is
// not. An answer B accepted carries the success Link its handler filled, which no refusal rule
// reads, so note says what it shows. Both are empty on any other route.
func identifierBaseLinkBeforeHandler(want identifierHeadRefusal, base httpAnswer) (failure, note string) {
	if !identifierRefusedBeforeHandler[want.Route] {
		return "", ""
	}
	got, wantLink := base.header.Values("Link"), want.Header.Values("Link")
	switch {
	case base.status < http.StatusBadRequest:
		return "", fmt.Sprintf("B accepted the form H refuses (status %d), with the success Link %q; H's refusal Link is %q", base.status, got, wantLink)
	case !slices.Equal(got, wantLink):
		return fmt.Sprintf("B refused the form (status %d) with Link %q on %s, want H's refusal Link %q", base.status, got, want.Route, wantLink), ""
	}
	return "", ""
}

// identifierCheckBaseLinkBeforeHandler fails t on identifierBaseLinkBeforeHandler's failure, and
// logs its note.
func identifierCheckBaseLinkBeforeHandler(t *testing.T, label string, want identifierHeadRefusal, base httpAnswer) {
	t.Helper()
	failure, note := identifierBaseLinkBeforeHandler(want, base)
	if failure != "" {
		t.Errorf("%s: %s", label, failure)
	}
	if note != "" {
		t.Logf("%s: %s", label, note)
	}
}

// identifierHeadRefusalDiffs is each way ans, the head's answer to method within window, is not
// want: its status; its body, byte for byte, of which a HEAD answer carries none; each header want
// names, with exactly its values, and no other header; one Content-Length, the length of the body
// the refusal writes; and one HTTP-date within window (verifyHTTPDate). The answer's body is named
// by its digest, since a leaked identifier would be in it.
func identifierHeadRefusalDiffs(want identifierHeadRefusal, method string, ans httpAnswer, window identifierTimeWindow) []string {
	var diffs []string
	if ans.status != want.Status {
		diffs = append(diffs, fmt.Sprintf("status=%d, want %d", ans.status, want.Status))
	}
	wantBody := want.Body
	if strings.EqualFold(method, http.MethodHead) {
		wantBody = nil
	}
	if want.BodyErr != nil {
		diffs = append(diffs, fmt.Sprintf("body (%d bytes, sha256=%s) on %s is not derived: %v", len(ans.body), sha256HexString(string(ans.body)), want.Route, want.BodyErr))
	} else if !bytes.Equal(ans.body, wantBody) {
		diffs = append(diffs, fmt.Sprintf("body (%d bytes, sha256=%s) is not the field's refusal %q", len(ans.body), sha256HexString(string(ans.body)), wantBody))
	}
	names := map[string]bool{"Content-Length": true, "Date": true}
	for name := range ans.header {
		names[http.CanonicalHeaderKey(name)] = true
	}
	for name := range want.Header {
		names[http.CanonicalHeaderKey(name)] = true
	}
	if want.LinkErr != nil {
		names["Link"] = true
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		got, present := headerValuesCanonical(ans.header, name)
		switch name {
		case "Content-Length":
			if length := strconv.Itoa(len(want.Body)); !slices.Equal(got, []string{length}) {
				diffs = append(diffs, fmt.Sprintf("header Content-Length=%q on %s, want the refusal body's length %s", got, want.Route, length))
			}
		case "Date":
			if !present {
				diffs = append(diffs, "header Date is absent on "+want.Route)
				continue
			}
			var res identifierComparisonResult
			verifyHTTPDate("head", identifierObservedAnswer{Header: ans.header, Window: window}, &res)
			diffs = append(diffs, res.Differences...)
		default:
			if name == "Link" && want.LinkErr != nil {
				diffs = append(diffs, fmt.Sprintf("header Link=%q on %s is not derived: %v", got, want.Route, want.LinkErr))
			} else if expected, _ := headerValuesCanonical(want.Header, name); !slices.Equal(got, expected) {
				diffs = append(diffs, fmt.Sprintf("header %s=%q on %s, want %q", name, got, want.Route, expected))
			}
		}
	}
	return diffs
}

// assertIdentifierHeadRefusal fails t on each way ans is not want (identifierHeadRefusalDiffs).
func assertIdentifierHeadRefusal(t *testing.T, label string, want identifierHeadRefusal, method string, ans httpAnswer, window identifierTimeWindow) {
	t.Helper()
	for _, diff := range identifierHeadRefusalDiffs(want, method, ans, window) {
		t.Errorf("%s: %s", label, diff)
	}
}

// TestIdentifierHeadRefusalIsTheFieldsWholeRefusal holds the head's expected lone-CR refusal to
// the field's refusal written out in full, with every header its route's chain sets and the Link
// of the successor its route declares, and the check to failing on each way an answer departs from
// it: another status or body byte, a header added, dropped or written otherwise, a Content-Length
// that is not the body's, a Date missing or outside the window, and each /api/v1 Link answered
// with another branch's link, a lone-CR value filled in, or another route's successor. A route
// whose Link the rule does not derive, or that no file declares, fails whatever Link it carries.
func TestIdentifierHeadRefusalIsTheFieldsWholeRefusal(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	window := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	const (
		deprecation   = "@1795824000"
		serviceDesc   = `</api/v2/openapi>; rel="service-desc"`
		askTitle      = `</api/v2>; rel="successor-version"; title="PUT /api/v2/asks/{id}/followers/{session_id}"`
		editsUnfilled = `</api/v2>; rel="successor-version"; title="POST /api/v2/artifacts/{id}/edits"`
	)
	src := func(method, pattern, successor string) []byte {
		return identifierRouteFileSource(method, strconv.Quote(pattern), successor)
	}
	routes, err := identifierParseV1Routes(map[string][]byte{
		"upload.go":   src("http.MethodPost", "/api/v1/issues/{key}/artifacts", `Successor: successorIs(http.MethodPost, "/issues/{key}/artifacts"),`),
		"patch.go":    src("http.MethodPatch", "/api/v1/issues/{key}", `Successor: successorIs(http.MethodPatch, "/issues/{key}"),`),
		"follow.go":   src("http.MethodPut", "/api/v1/asks/{id}/followers/{session_id}", `Successor: successorIs(http.MethodPut, "/asks/{id}/followers/{session_id}"),`),
		"comments.go": src("http.MethodPut", "/api/v1/comments/{id}/followers/{session_id}", ""),
		"answer.go":   src("http.MethodPost", "/api/v1/asks/{id}/answer", `Successor: successorIs(http.MethodPut, "/asks/{id}/state"),`),
		"edits.go":    src("http.MethodPost", "/api/v1/issues/{key}/artifacts/{slug}/edits", `Successor: deletedFor(http.MethodPost, "/artifacts/{id}/edits"),`),
		"restores.go": src("http.MethodPost", "/api/v1/issues/{key}/artifacts/{slug}/restores", `Successor: deletedFor(http.MethodPost, "/artifacts/{id}/restores"),`),
		"status.go":   src("http.MethodPost", "/api/v1/issues/{key}/status-change", `Successor: successorIs(http.MethodPatch, "/issues/{key}"),`),
	}, identifierNoConstant, func(route string) bool { return route == "PUT /api/v1/comments/{id}/followers/{session_id}" })
	if err != nil {
		t.Fatal(err)
	}
	type linkMutant struct{ name, link string }
	for _, c := range []struct {
		name, method, pattern, branch, path, code, field string
		body, link                                       string
		mutants                                          []linkMutant
	}{
		{
			name: "v2", method: http.MethodPatch, pattern: "/api/v2/issues/{key}", branch: "plain", path: "/api/v2/issues/K-1?session=s",
			code: "LABELS_INPUT", field: "labels[]",
			body: `{"code":"LABELS_INPUT","error":"labels holds a lone carriage return; remove the lone carriage return"}` + "\n",
			link: serviceDesc, mutants: []linkMutant{{"successor-link-on-v2", `</api/v2/issues/K-1>; rel="successor-version"`}},
		},
		{
			name: "v2-patch-plain-actor-carries-no-changed", method: http.MethodPatch, pattern: "/api/v2/issues/{key}", branch: "plain", path: "/api/v2/issues/K-1",
			code: "ACTOR_KIND", field: "actor.id",
			body: `{"code":"ACTOR_KIND","error":"actor.id holds a lone carriage return; remove the lone carriage return"}` + "\n",
			link: serviceDesc, mutants: []linkMutant{{"successor-link-on-v2", `</api/v2/issues/K-1>; rel="successor-version"`}},
		},
		{
			name: "v1-filled", method: http.MethodPost, pattern: "/api/v1/issues/{key}/artifacts", path: "/api/v1/issues/K-1/artifacts?actor=a",
			code: "ACTOR_KIND", field: "form:actor",
			body: `{"code":"ACTOR_KIND","error":"actor.id holds a lone carriage return; remove the lone carriage return"}` + "\n",
			link: `</api/v2/issues/K-1/artifacts>; rel="successor-version"`,
			mutants: []linkMutant{
				{"unfilled-link-where-the-request-fills-it", `</api/v2>; rel="successor-version"; title="POST /api/v2/issues/{key}/artifacts"`},
				{"another-path-value", `</api/v2/issues/K-2/artifacts>; rel="successor-version"`},
				{"another-routes-successor", `</api/v2/issues/K-1/comments>; rel="successor-version"`},
			},
		},
		{
			name: "v1-filled-dotted-field", method: http.MethodPatch, pattern: "/api/v1/issues/{key}", path: "/api/v1/issues/K-1",
			code: "INVALID_URL", field: "external_links[].url",
			body:    `{"code":"INVALID_URL","error":"external_links.url holds a lone carriage return; remove the lone carriage return"}` + "\n",
			link:    `</api/v2/issues/K-1>; rel="successor-version"`,
			mutants: []linkMutant{{"generic-link", `</api/v2>; rel="successor-version"`}},
		},
		{
			name: "v1-unfilled-by-lone-cr", method: http.MethodPut, pattern: "/api/v1/asks/{id}/followers/{session_id}", path: "/api/v1/asks/a-1/followers/LEFT%0DRIGHT",
			code: "FOLLOWER_INPUT", field: "path:session_id",
			body: `{"code":"FOLLOWER_INPUT","error":"session_id holds a lone carriage return; remove the lone carriage return"}` + "\n",
			link: askTitle,
			mutants: []linkMutant{
				{"filled-with-the-lone-cr", `</api/v2/asks/a-1/followers/LEFT%0DRIGHT>; rel="successor-version"`},
				{"wrong-title", `</api/v2>; rel="successor-version"; title="PUT /api/v2/comments/{id}/followers/{session_id}"`},
				{"no-title", `</api/v2>; rel="successor-version"`},
			},
		},
		{
			name: "v1-awaiting-v2", method: http.MethodPut, pattern: "/api/v1/comments/{id}/followers/{session_id}", path: "/api/v1/comments/c-1/followers/LEFT%0DRIGHT",
			code: "FOLLOWER_INPUT", field: "path:session_id",
			body:    `{"code":"FOLLOWER_INPUT","error":"session_id holds a lone carriage return; remove the lone carriage return"}` + "\n",
			link:    `</api/v2>; rel="successor-version"`,
			mutants: []linkMutant{{"unfilled-title", `</api/v2>; rel="successor-version"; title="PUT /api/v2/comments/{id}/followers/{session_id}"`}},
		},
		{
			name: "v1-successor-of-another-pattern", method: http.MethodPost, pattern: "/api/v1/asks/{id}/answer", path: "/api/v1/asks/a-1/answer",
			code: "ACT_SESSION_INPUT", field: "actor.id",
			body: `{"code":"ACT_SESSION_INPUT","error":"actor.id holds a lone carriage return; remove the lone carriage return"}` + "\n",
			link: `</api/v2/asks/a-1/state>; rel="successor-version"`,
			mutants: []linkMutant{
				{"the-route's-own-pattern-at-v2", `</api/v2/asks/a-1/answer>; rel="successor-version"`},
				{"another-routes-successor", `</api/v2/comments/a-1/state>; rel="successor-version"`},
			},
		},
		{
			name: "v1-refused-before-the-handler-resolves", method: http.MethodPost, pattern: "/api/v1/issues/{key}/artifacts/{slug}/edits", path: "/api/v1/issues/K-1/artifacts/doc/edits",
			code: "ACTOR_KIND", field: "actor.id",
			body: `{"code":"ACTOR_KIND","error":"actor.id holds a lone carriage return; remove the lone carriage return"}` + "\n",
			link: editsUnfilled,
			mutants: []linkMutant{
				{"the-handler's-success-link", `</api/v2/artifacts/d-1/edits>; rel="successor-version"`},
				{"no-title", `</api/v2>; rel="successor-version"`},
				{"another-routes-unfilled-link", `</api/v2>; rel="successor-version"; title="POST /api/v2/artifacts/{id}/versions"`},
			},
		},
		{
			name: "v1-status-change-layers-changed", method: http.MethodPost, pattern: "/api/v1/issues/{key}/status-change", path: "/api/v1/issues/K-1/status-change",
			code: "ACTOR_KIND", field: "actor.id",
			body:    `{"code":"ACTOR_KIND","error":"actor.id holds a lone carriage return; remove the lone carriage return","changed":[]}` + "\n",
			link:    `</api/v2/issues/K-1>; rel="successor-version"`,
			mutants: []linkMutant{{"generic-link", `</api/v2>; rel="successor-version"`}},
		},
		{
			name: "v2-patch-status-change-form-carries-changed", method: http.MethodPatch, pattern: "/api/v2/issues/{key}", branch: "status-change", path: "/api/v2/issues/K-1",
			code: "ACTOR_KIND", field: "actor.id",
			body:    `{"code":"ACTOR_KIND","error":"actor.id holds a lone carriage return; remove the lone carriage return","changed":[]}` + "\n",
			link:    serviceDesc,
			mutants: []linkMutant{{"successor-link-on-v2", `</api/v2/issues/K-1>; rel="successor-version"`}},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			v1 := strings.HasPrefix(c.pattern, "/api/v1/")
			want := identifierExpectedHeadRefusal(c.method, c.pattern, c.branch, c.path, http.StatusBadRequest, c.code, c.field, "", routes)
			if string(want.Body) != c.body {
				t.Errorf("expected body = %q, want the field's refusal %q", want.Body, c.body)
			}
			if got := want.Header.Values("Link"); !slices.Equal(got, []string{c.link}) {
				t.Errorf("expected Link = %q, want exactly %q", got, c.link)
			}
			answer := func() httpAnswer {
				header := http.Header{
					"Content-Type":           {"application/json"},
					"Content-Length":         {strconv.Itoa(len(c.body))},
					"Date":                   {start.Add(time.Second).Format(http.TimeFormat)},
					"Link":                   {c.link},
					"Vary":                   {"Accept-Encoding", "Dispatch-Trees"},
					"X-Content-Type-Options": {"nosniff"},
				}
				if v1 {
					header.Set("Deprecation", deprecation)
				}
				return httpAnswer{status: http.StatusBadRequest, header: header, body: []byte(c.body)}
			}
			if diffs := identifierHeadRefusalDiffs(want, c.method, answer(), window); len(diffs) != 0 {
				t.Fatalf("the field's whole refusal must pass: %v", diffs)
			}
			setBody := func(body string) func(*httpAnswer) {
				return func(a *httpAnswer) { a.body = []byte(body) }
			}
			type mutant struct {
				name, names string
				apply       func(*httpAnswer)
			}
			mutants := []mutant{
				{"another-status", "status=", func(a *httpAnswer) { a.status = http.StatusForbidden }},
				{"another-field", "is not the field's refusal", setBody(strings.Replace(c.body, `"error":"`, `"error":"session `, 1))},
				{"another-code", "is not the field's refusal", setBody(strings.Replace(c.body, c.code, "INVALID_INPUT", 1))},
				{"no-trailing-line-feed", "is not the field's refusal", setBody(strings.TrimSuffix(c.body, "\n"))},
				{"changed-member-flipped", "is not the field's refusal", setBody(identifierFlipChanged(c.body))},
				{"key-named-back", "header Idempotency-Key", func(a *httpAnswer) { a.header.Set("Idempotency-Key", "k-1") }},
				{"no-nosniff", "header X-Content-Type-Options", func(a *httpAnswer) { a.header.Del("X-Content-Type-Options") }},
				{"vary-in-one-line", "header Vary", func(a *httpAnswer) { a.header.Set("Vary", "Accept-Encoding, Dispatch-Trees") }},
				{"another-type", "header Content-Type", func(a *httpAnswer) { a.header.Set("Content-Type", "text/plain; charset=utf-8") }},
				{"length-not-the-body's", "header Content-Length", func(a *httpAnswer) { a.header.Set("Content-Length", strconv.Itoa(len(c.body)-1)) }},
				{"no-length", "header Content-Length", func(a *httpAnswer) { a.header.Del("Content-Length") }},
				{"no-date", "header Date is absent", func(a *httpAnswer) { a.header.Del("Date") }},
				{"date-outside-the-window", "header:Date", func(a *httpAnswer) { a.header.Set("Date", start.Add(time.Hour).Format(http.TimeFormat)) }},
				{"no-link", "header Link", func(a *httpAnswer) { a.header.Del("Link") }},
			}
			if v1 {
				mutants = append(mutants, mutant{"no-deprecation", "header Deprecation", func(a *httpAnswer) { a.header.Del("Deprecation") }})
			} else {
				mutants = append(mutants, mutant{"deprecation-on-v2", "header Deprecation", func(a *httpAnswer) { a.header.Set("Deprecation", deprecation) }})
			}
			for _, m := range c.mutants {
				mutants = append(mutants, mutant{"link-" + m.name, "header Link", func(a *httpAnswer) { a.header.Set("Link", m.link) }})
			}
			for _, m := range mutants {
				ans := answer()
				m.apply(&ans)
				diffs := identifierHeadRefusalDiffs(want, c.method, ans, window)
				if !slices.ContainsFunc(diffs, func(d string) bool { return strings.Contains(d, m.names) }) {
					t.Errorf("%s: an answer with %s must fail naming %q: %v", c.name, m.name, m.names, diffs)
				}
				if strings.HasPrefix(m.names, "header Link") && !slices.ContainsFunc(diffs, func(d string) bool {
					return strings.Contains(d, want.Route) && strings.Contains(d, strconv.Quote(c.link))
				}) {
					t.Errorf("%s: a wrong Link must fail naming the route %s and the expected %q: %v", m.name, want.Route, c.link, diffs)
				}
			}
			head := answer()
			head.body = nil
			if diffs := identifierHeadRefusalDiffs(want, http.MethodHead, head, window); len(diffs) != 0 {
				t.Errorf("a HEAD refusal carries the GET body's length and no body: %v", diffs)
			}
			if diffs := identifierHeadRefusalDiffs(want, http.MethodHead, answer(), window); len(diffs) == 0 {
				t.Error("a HEAD refusal that carries body bytes must fail")
			}
		})
	}
	for _, c := range []struct{ name, pattern, path, reason string }{
		{"successor-the-handler-resolves-on-a-route-no-ruling-names", "/api/v1/issues/{key}/artifacts/{slug}/restores", "/api/v1/issues/K-1/artifacts/doc/restores", "{id}, a value only its handler resolves"},
		{"route-no-file-declares", "/api/v1/issues/{key}/risks", "/api/v1/issues/K-1/risks", "no route file or row of package api declares POST /api/v1/issues/{key}/risks"},
	} {
		want := identifierExpectedHeadRefusal(http.MethodPost, c.pattern, "", c.path, http.StatusBadRequest, "ACTOR_KIND", "actor.id", "", routes)
		if want.LinkErr == nil || !strings.Contains(want.LinkErr.Error(), c.reason) {
			t.Errorf("%s: the Link must not be derived, saying %q: %v", c.name, c.reason, want.LinkErr)
		}
		body := string(want.Body)
		for _, link := range []string{"", `</api/v2>; rel="successor-version"; title="POST /api/v2/artifacts/{id}/restores"`, `</api/v2>; rel="successor-version"`} {
			header := http.Header{
				"Content-Type":           {"application/json"},
				"Content-Length":         {strconv.Itoa(len(body))},
				"Date":                   {start.Add(time.Second).Format(http.TimeFormat)},
				"Deprecation":            {deprecation},
				"Vary":                   {"Accept-Encoding", "Dispatch-Trees"},
				"X-Content-Type-Options": {"nosniff"},
			}
			if link != "" {
				header.Set("Link", link)
			}
			diffs := identifierHeadRefusalDiffs(want, http.MethodPost, httpAnswer{status: http.StatusBadRequest, header: header, body: want.Body}, window)
			if len(diffs) != 1 || !strings.Contains(diffs[0], "header Link=") || !strings.Contains(diffs[0], "is not derived") || !strings.Contains(diffs[0], "POST "+c.pattern) {
				t.Errorf("%s: a refusal carrying Link %q must fail on its Link alone, naming the route and why it is not derived: %v", c.name, link, diffs)
			}
		}
	}
	edits := identifierExpectedHeadRefusal(http.MethodPost, "/api/v1/issues/{key}/artifacts/{slug}/edits", "", "/api/v1/issues/K-1/artifacts/doc/edits", http.StatusBadRequest, "ACTOR_KIND", "actor.id", "", routes)
	answer := identifierExpectedHeadRefusal(http.MethodPost, "/api/v1/asks/{id}/answer", "", "/api/v1/asks/a-1/answer", http.StatusBadRequest, "ACT_SESSION_INPUT", "actor.id", "", routes)
	base := func(status int, link string) httpAnswer {
		return httpAnswer{status: status, header: http.Header{"Link": {link}}}
	}
	for _, c := range []struct {
		name             string
		want             identifierHeadRefusal
		base             httpAnswer
		failure, noted   bool
		failureNamesLink string
	}{
		{"b-refuses-with-h's-link", edits, base(http.StatusBadRequest, editsUnfilled), false, false, ""},
		{"b-refuses-with-the-success-link", edits, base(http.StatusBadRequest, `</api/v2/artifacts/d-1/edits>; rel="successor-version"`), true, false, editsUnfilled},
		{"b-refuses-with-no-title", edits, base(http.StatusForbidden, `</api/v2>; rel="successor-version"`), true, false, editsUnfilled},
		{"b-accepts-with-the-success-link", edits, base(http.StatusOK, `</api/v2/artifacts/d-1/edits>; rel="successor-version"`), false, true, ""},
		{"route-no-ruling-names", answer, base(http.StatusBadRequest, `</api/v2>; rel="successor-version"`), false, false, ""},
	} {
		failure, note := identifierBaseLinkBeforeHandler(c.want, c.base)
		if (failure != "") != c.failure || (note != "") != c.noted {
			t.Errorf("%s: failure %q, note %q; want failure=%t note=%t", c.name, failure, note, c.failure, c.noted)
		}
		if c.failureNamesLink != "" && (!strings.Contains(failure, c.want.Route) || !strings.Contains(failure, strconv.Quote(c.failureNamesLink))) {
			t.Errorf("%s: the failure must name %s and H's Link %q: %q", c.name, c.want.Route, c.failureNamesLink, failure)
		}
	}
}

// TestIdentifierHeadRefusalNamesThePresentedTokensExpiry holds the head's expected lone-CR refusal
// to the limited-token gate's Dispatch-Token-Expires: the refusal of a request whose personal token
// resolved carries exactly that token's expiry, and every other refusal carries none. Each way an
// answer departs from that fails naming the header: the expiry absent, another token's, a second
// line, and the header on the refusal of a request that presented no personal token.
func TestIdentifierHeadRefusalNamesThePresentedTokensExpiry(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 23, 6, 49, 0, 0, time.UTC)
	window := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	const (
		expires = "2027-03-23T06:49:24.023669Z"
		other   = "2027-03-23T07:00:14.27637Z"
		body    = `{"code":"LABELS_INPUT","error":"labels holds a lone carriage return; remove the lone carriage return"}` + "\n"
		header  = "header " + identifierTokenExpiresHeader
	)
	expected := func(tokenExpires string) identifierHeadRefusal {
		return identifierExpectedHeadRefusal(http.MethodPatch, "/api/v2/issues/{key}", "plain", "/api/v2/issues/K-1", http.StatusBadRequest, "LABELS_INPUT", "labels[]", tokenExpires, nil)
	}
	personToken, noPersonalToken := expected(expires), expected("")
	answer := func(expiries ...string) httpAnswer {
		h := http.Header{
			"Content-Type":           {"application/json"},
			"Content-Length":         {strconv.Itoa(len(body))},
			"Date":                   {start.Add(time.Second).Format(http.TimeFormat)},
			"Link":                   {wtobLinkV2ServiceDesc},
			"Vary":                   {"Accept-Encoding", "Dispatch-Trees"},
			"X-Content-Type-Options": {"nosniff"},
		}
		for _, value := range expiries {
			h.Add(identifierTokenExpiresHeader, value)
		}
		return httpAnswer{status: http.StatusBadRequest, header: h, body: []byte(body)}
	}
	for _, c := range []struct {
		name   string
		want   identifierHeadRefusal
		answer httpAnswer
	}{
		{"a-personal-token's-refusal-names-its-expiry", personToken, answer(expires)},
		{"another-credential's-refusal-names-none", noPersonalToken, answer()},
	} {
		if diffs := identifierHeadRefusalDiffs(c.want, http.MethodPatch, c.answer, window); len(diffs) != 0 {
			t.Errorf("%s must pass: %v", c.name, diffs)
		}
	}
	for _, c := range []struct {
		name   string
		want   identifierHeadRefusal
		answer httpAnswer
	}{
		{"the-expiry-absent-from-a-personal-token's-refusal", personToken, answer()},
		{"another-token's-expiry", personToken, answer(other)},
		{"a-second-line", personToken, answer(expires, expires)},
		{"the-header-on-another-credential's-refusal", noPersonalToken, answer(expires)},
	} {
		diffs := identifierHeadRefusalDiffs(c.want, http.MethodPatch, c.answer, window)
		if len(diffs) != 1 || !strings.HasPrefix(diffs[0], header+"=") {
			t.Errorf("%s must fail on %s alone: %v", c.name, header, diffs)
			continue
		}
		t.Logf("must-fail control %s: %s", c.name, diffs[0])
	}
}

// identifierFlipChanged is body, one refusal object and its line feed, with "changed":[] taken out
// where it is the last member and added as the last member where it is absent.
func identifierFlipChanged(body string) string {
	if flipped := strings.Replace(body, `,"changed":[]}`, "}", 1); flipped != body {
		return flipped
	}
	return strings.TrimSuffix(body, "}\n") + `,"changed":[]}` + "\n"
}

// identifierRouteFileSource is a route file of package api declaring method, an expression, on
// pattern, an expression, with the routeDecl fields extra states.
func identifierRouteFileSource(method, pattern, extra string) []byte {
	return []byte("package api\n\nvar _ = declareRoute(routeDecl{\n\tMethod: " + method + ",\n\tPattern: " + pattern + ",\n" + extra + "\n})\n")
}

// identifierRowFileSource is a row file of package api whose routeRow states fields after a
// statement of its own.
func identifierRowFileSource(fields string) []byte {
	return []byte("package api\n\nvar _ = declareRow(func(s *server) routeRow {\n\tdescription := \"made up\"\n\treturn routeRow{" + fields + ", Description: description}\n})\n")
}

func identifierNoConstant(name string) (string, error) {
	return "", fmt.Errorf("no constant %s", name)
}

// TestIdentifierV1SuccessorsFillByTheSpecsRule reads made-up declarations of each shape the route
// files use and holds the Link of a refusal on each to the spec's rule: a binding's literal and its
// path value; a successor of another pattern, such as a /state row; a query template and a
// binding read from the query; a test hook's /api/v2/_test path; a row served at both versions; a
// pattern a constant names; and whenNone, which no refusal reads. A lone CR in a path or query
// value the fill uses gives the unfilled Link naming the successor, while one in a value the fill
// does not use, a CRLF and a literal backslash-r keep the filled Link. A route that names no
// successor links GET /api/v2. Each route identifierRefusedBeforeHandler names, whose successor
// needs a value only its handler resolves, gives the unfilled Link; a route of the same shape that
// it does not name, or one that needs a query value the request lacks, derives no Link.
func TestIdentifierV1SuccessorsFillByTheSpecsRule(t *testing.T) {
	t.Parallel()
	src := func(method, pattern, extra string) []byte {
		return identifierRouteFileSource(method, pattern, extra)
	}
	routes, err := identifierParseV1Routes(map[string][]byte{
		"state.go":     src("http.MethodPut", `"/api/v1/me/issues/{key}/state"`, `Successor: successorIs(http.MethodPatch, "/me/marks/{kind}/{id}", "kind=issue", "id={key}"),`),
		"answer.go":    src("http.MethodPost", `"/api/v1/asks/{id}/answer"`, `Successor: successorIs(http.MethodPut, "/asks/{id}/state"),`),
		"reviews.go":   src("http.MethodPost", `"/api/v1/artifacts/{id}/versions/{number}/reviews"`, `Successor: successorIs(http.MethodPost, "/artifacts/{id}/reviews"),`),
		"edits.go":     src("http.MethodPost", `"/api/v1/issues/{key}/artifacts/{slug}/edits"`, `Successor: deletedFor(http.MethodPost, "/artifacts/{id}/edits"),`),
		"versions.go":  src("http.MethodPost", `"/api/v1/issues/{key}/artifacts/{slug}/versions"`, `Successor: deletedFor(http.MethodPost, "/artifacts/{id}/versions"),`),
		"pedits.go":    src("http.MethodPost", `"/api/v1/projects/{key}/artifacts/{slug}/edits"`, `Successor: deletedFor(http.MethodPost, "/artifacts/{id}/edits"),`),
		"pversions.go": src("http.MethodPost", `"/api/v1/projects/{key}/artifacts/{slug}/versions"`, `Successor: deletedFor(http.MethodPost, "/artifacts/{id}/versions"),`),
		"keep.go":      src("http.MethodPost", `"/api/v1/artifacts/{id}/blocks/{block_id}/keep"`, `Successor: successorIs(http.MethodPut, "/issues/{key}/decisions/{block_id}/state"),`),
		"restores.go":  src("http.MethodPost", `"/api/v1/issues/{key}/artifacts/{slug}/restores"`, `Successor: deletedFor(http.MethodPost, "/artifacts/{id}/restores"),`),
		"slug.go":      src("http.MethodGet", `"/api/v1/issues/{key}/artifacts/{slug}"`, `Successor: deletedFor(http.MethodGet, "/issues/{key}/artifacts?slug={slug}"),`),
		"sources.go":   src("http.MethodGet", `"/api/v1/architecture-sources"`, `Successor: deletedFor(http.MethodGet, "/projects/{key}/architecture-sources").whenNone("/projects"),`),
		"copies.go":    src("http.MethodPost", `"/api/v1/near-copy-checks"`, `Successor: successorIs(http.MethodGet, "/projects/{key}/near-copy-checks", "key={project}"),`),
		"follow.go":    src("http.MethodPut", `"/api/v1/comments/{id}/followers/{session_id}"`, ""),
		"hook.go":      src("http.MethodPost", `"/api/v1/agents/{session_id}/stream/_test/publish"`, "TestHook: true,"),
		"catalogue.go": src("http.MethodGet", "goingCataloguePath", `Successor: successorIs(http.MethodGet, "/going/catalogue"),`),
		"interrupt.go": identifierRowFileSource(`Method: http.MethodPost, Pattern: "/agents/{session_id}/interrupts"`),
		"agents.go":    identifierRowFileSource(`Method: http.MethodGet, Pattern: "/agents", Versions: onlyV2`),
	}, func(name string) (string, error) {
		if name == "goingCataloguePath" {
			return "/api/v1/going/catalogue", nil
		}
		return identifierNoConstant(name)
	}, func(route string) bool { return route == "PUT /api/v1/comments/{id}/followers/{session_id}" })
	if err != nil {
		t.Fatal(err)
	}
	if _, served := routes["GET /api/v1/agents"]; served {
		t.Error("a row /api/v2 alone serves must declare no /api/v1 route")
	}
	if none := routes["GET /api/v1/architecture-sources"].None; none != "/projects" {
		t.Errorf("whenNone read as %q, want /projects", none)
	}
	const rel = `>; rel="successor-version"`
	unfilled := func(successor string) string { return `</api/v2>; rel="successor-version"; title="` + successor + `"` }
	const (
		state     = "PUT /api/v1/me/issues/{key}/state"
		slug      = "GET /api/v1/issues/{key}/artifacts/{slug}"
		edits     = "POST /api/v1/issues/{key}/artifacts/{slug}/edits"
		copies    = "POST /api/v1/near-copy-checks"
		handler   = "{id}, a value only its handler resolves"
		noProject = "the query value {project}, which the request does not carry"
	)
	for _, c := range []struct{ route, path, want, err string }{
		{state, "/api/v1/me/issues/K-1/state", "</api/v2/me/marks/issue/K-1" + rel, ""},
		{state, "/api/v1/me/issues/K%0D1/state", unfilled("PATCH /api/v2/me/marks/{kind}/{id}"), ""},
		{state, "/api/v1/me/issues/K%0D%0A1/state", "</api/v2/me/marks/issue/K%0D%0A1" + rel, ""},
		{state, "/api/v1/me/issues/K%5Cr1/state", "</api/v2/me/marks/issue/K%5Cr1" + rel, ""},
		{"POST /api/v1/asks/{id}/answer", "/api/v1/asks/a-1/answer", "</api/v2/asks/a-1/state" + rel, ""},
		{"POST /api/v1/artifacts/{id}/versions/{number}/reviews", "/api/v1/artifacts/d-1/versions/2%0D/reviews", "</api/v2/artifacts/d-1/reviews" + rel, ""},
		{edits, "/api/v1/issues/K-1/artifacts/doc/edits", unfilled("POST /api/v2/artifacts/{id}/edits"), ""},
		{edits, "/api/v1/issues/K-1/artifacts/do%0Dc/edits", unfilled("POST /api/v2/artifacts/{id}/edits"), ""},
		{"POST /api/v1/issues/{key}/artifacts/{slug}/versions", "/api/v1/issues/K-1/artifacts/doc/versions", unfilled("POST /api/v2/artifacts/{id}/versions"), ""},
		{"POST /api/v1/projects/{key}/artifacts/{slug}/edits", "/api/v1/projects/P/artifacts/doc/edits", unfilled("POST /api/v2/artifacts/{id}/edits"), ""},
		{"POST /api/v1/projects/{key}/artifacts/{slug}/versions", "/api/v1/projects/P/artifacts/doc/versions", unfilled("POST /api/v2/artifacts/{id}/versions"), ""},
		{"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep", "/api/v1/artifacts/d-1/blocks/b-1/keep?session=s%0D1", unfilled("PUT /api/v2/issues/{key}/decisions/{block_id}/state"), ""},
		{"POST /api/v1/issues/{key}/artifacts/{slug}/restores", "/api/v1/issues/K-1/artifacts/doc/restores", "", handler},
		{slug, "/api/v1/issues/K-1/artifacts/a%20b.md", "</api/v2/issues/K-1/artifacts?slug=a+b.md" + rel, ""},
		{slug, "/api/v1/issues/K-1/artifacts/a%0Db.md", unfilled("GET /api/v2/issues/{key}/artifacts"), ""},
		{"GET /api/v1/architecture-sources", "/api/v1/architecture-sources", "", "{key}, a value only its handler resolves"},
		{copies, "/api/v1/near-copy-checks?project=P-1", "</api/v2/projects/P-1/near-copy-checks" + rel, ""},
		{copies, "/api/v1/near-copy-checks?project=P%0D1", unfilled("GET /api/v2/projects/{key}/near-copy-checks"), ""},
		{copies, "/api/v1/near-copy-checks", "", noProject},
		{"PUT /api/v1/comments/{id}/followers/{session_id}", "/api/v1/comments/c-1/followers/s%0D1", `</api/v2>; rel="successor-version"`, ""},
		{"POST /api/v1/agents/{session_id}/stream/_test/publish", "/api/v1/agents/s-1/stream/_test/publish?session=s%0D1", "</api/v2/_test/agents/s-1/stream/publish" + rel, ""},
		{"POST /api/v1/agents/{session_id}/interrupts", "/api/v1/agents/s-1/interrupts", "</api/v2/agents/s-1/interrupts" + rel, ""},
		{"GET /api/v1/going/catalogue", "/api/v1/going/catalogue", "</api/v2/going/catalogue" + rel, ""},
	} {
		route, declared := routes[c.route]
		if !declared {
			t.Errorf("%s is not declared", c.route)
			continue
		}
		got, err := identifierV1RefusalLink(route, c.path)
		switch {
		case c.err != "":
			if err == nil || !strings.Contains(err.Error(), c.err) || !strings.Contains(err.Error(), c.route) {
				t.Errorf("%s on %s: Link %q, %v; want no Link, naming the route and %q", c.route, c.path, got, err, c.err)
			}
		case err != nil || got != c.want:
			t.Errorf("%s on %s: Link %q, %v; want %q", c.route, c.path, got, err, c.want)
		}
	}
}

// TestIdentifierV1SuccessorReaderRefusesAShapeItDoesNotKnow holds the declaration reader to
// failing, naming the file, on each value of a field it reads in a shape it does not know, rather
// than taking a successor it guessed, and on a route file that names no successor and is neither a
// test hook nor a route that awaits its /api/v2 route.
func TestIdentifierV1SuccessorReaderRefusesAShapeItDoesNotKnow(t *testing.T) {
	t.Parallel()
	file := func(method, pattern, extra string) map[string][]byte {
		return map[string][]byte{"route.go": identifierRouteFileSource(method, pattern, extra)}
	}
	const (
		post    = "http.MethodPost"
		pattern = `"/api/v1/things/{id}"`
		next    = `Successor: successorIs(http.MethodPut, "/things/{id}/state"),`
	)
	if routes, err := identifierParseV1Routes(file(post, pattern, next), identifierNoConstant, func(string) bool { return false }); err != nil || len(routes) != 1 {
		t.Fatalf("the well-formed declaration must read: %d routes, %v", len(routes), err)
	}
	twice := file(post, pattern, next)
	twice["again.go"] = twice["route.go"]
	for _, c := range []struct {
		name  string
		src   map[string][]byte
		names string
	}{
		{"successor-variable", file(post, pattern, "Successor: thingSuccessor,"), "route.go"},
		{"successor-of-another-function", file(post, pattern, `Successor: successorFor(http.MethodPut, "/things/{id}"),`), "route.go"},
		{"successor-of-too-few-arguments", file(post, pattern, `Successor: successorIs(http.MethodPut),`), "route.go"},
		{"binding-variable", file(post, pattern, `Successor: successorIs(http.MethodPut, "/things/{id}", binding),`), "route.go"},
		{"binding-without-a-value", file(post, pattern, `Successor: successorIs(http.MethodPut, "/things/{id}", "id"),`), "route.go"},
		{"when-none-variable", file(post, pattern, `Successor: deletedFor(http.MethodGet, "/things/{id}").whenNone(list),`), "route.go"},
		{"chained-other-than-when-none", file(post, pattern, `Successor: deletedFor(http.MethodGet, "/things/{id}").also("/x"),`), "route.go"},
		{"successor-method-variable", file(post, pattern, `Successor: successorIs(method, "/things/{id}"),`), "route.go"},
		{"method-variable", file("method", pattern, next), "route.go"},
		{"method-string", file(`"POST"`, pattern, next), "route.go"},
		{"pattern-unknown-constant", file(post, "thingsPath", next), "route.go"},
		{"pattern-built", file(post, `"/api/v1/" + "things"`, next), "route.go"},
		{"not-an-api-v1-pattern", file(post, `"/things/{id}"`, next), "route.go"},
		{"test-hook-naming-a-successor", file(post, pattern, "TestHook: true,\n"+next), "route.go"},
		{"test-hook-variable", file(post, pattern, "TestHook: hook,"), "route.go"},
		{"no-successor-and-not-awaiting", file(post, pattern, ""), "route.go"},
		{"unkeyed-field", map[string][]byte{"route.go": []byte("package api\n\nvar _ = declareRoute(routeDecl{http.MethodPost, \"/api/v1/things\"})\n")}, "route.go"},
		{"no-declaration", map[string][]byte{"route.go": []byte("package api\n\nvar thing = 1\n")}, "route.go"},
		{"two-declarations", map[string][]byte{"route.go": append(identifierRouteFileSource(post, pattern, next), "var _ = declareRoute(routeDecl{})\n"...)}, "route.go"},
		{"the-same-route-twice", twice, "route.go"},
		{"row-of-unknown-versions", map[string][]byte{"row.go": identifierRowFileSource(`Method: http.MethodPost, Pattern: "/things", Versions: onlyV1`)}, "row.go"},
		{"row-returning-twice", map[string][]byte{"row.go": []byte("package api\n\nvar _ = declareRow(func(s *server) routeRow {\n\tif s == nil {\n\t\treturn routeRow{Method: http.MethodPost, Pattern: \"/a\"}\n\t}\n\treturn routeRow{Method: http.MethodPost, Pattern: \"/b\"}\n})\n")}, "row.go"},
		{"row-method-variable", map[string][]byte{"row.go": identifierRowFileSource(`Method: method, Pattern: "/things"`)}, "row.go"},
	} {
		_, err := identifierParseV1Routes(c.src, identifierNoConstant, func(string) bool { return false })
		if err == nil || !strings.Contains(err.Error(), c.names) {
			t.Errorf("%s: the reader must fail naming %s: %v", c.name, c.names, err)
		}
	}
}

// TestIdentifierControlEntriesV1RoutesAreDeclared reads the successor of every /api/v1 route a
// control or answered-by entry of the identifier inventory names from the route files of the tree
// the harness runs, so a declaration the reader does not know fails here rather than in a live
// case. Each route whose refusal Link the spec's rule derives none for on a clean path is logged
// with why; its live refusal fails on its Link.
func TestIdentifierControlEntriesV1RoutesAreDeclared(t *testing.T) {
	t.Parallel()
	routes, err := identifierTreeV1Routes()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, entry := range loadIdentifierInventory(t).Entries {
		name := entry.Method + " " + entry.Pattern
		refused := entry.Control != nil && !entry.Unreachable || len(entry.AnsweredBy) > 0
		if !refused || !strings.HasPrefix(entry.Pattern, "/api/v1/") || seen[name] {
			continue
		}
		seen[name] = true
		route, declared := routes[name]
		if !declared {
			t.Errorf("%s (%s): no route file or row declares it", name, entry.ID)
			continue
		}
		segments := strings.Split(route.Pattern, "/")
		for i, segment := range segments {
			if strings.HasPrefix(segment, "{") {
				segments[i] = "x"
			}
		}
		if _, err := identifierV1RefusalLink(route, strings.Join(segments, "/")); err != nil {
			t.Logf("%s (%s): %v", name, route.File, err)
		}
	}
	if len(seen) == 0 {
		t.Fatal("the inventory names no /api/v1 route a control or answered-by form refuses")
	}
}

func captureR4TableRows(t *testing.T, pool *pgxpool.Pool, table string, pkColumns, columns []string, whereSQL string, args ...any) []r4TableRow {
	t.Helper()
	identifierInventoryPhase(t, "snapshot")
	if !isSafeSQLIdent(table) {
		t.Fatalf("captureR4TableRows: invalid table %q", table)
	}
	if len(pkColumns) == 0 || len(columns) == 0 {
		t.Fatalf("captureR4TableRows(%s): pkColumns and columns must be non-empty", table)
	}
	selectSet := map[string]bool{}
	var selectCols []string
	for _, c := range append(slices.Clone(pkColumns), columns...) {
		if !isSafeSQLIdent(c) {
			t.Fatalf("captureR4TableRows(%s): invalid column %q", table, c)
		}
		if !selectSet[c] {
			selectSet[c] = true
			selectCols = append(selectCols, `"`+c+`"`)
		}
	}
	orderCols := make([]string, len(pkColumns))
	for i, c := range pkColumns {
		orderCols[i] = `"` + c + `"`
	}
	query := fmt.Sprintf(`SELECT row_to_json(r)::text FROM (SELECT %s FROM "%s"`, strings.Join(selectCols, ", "), table)
	if strings.TrimSpace(whereSQL) != "" {
		query += " WHERE " + whereSQL
	}
	query += " ORDER BY " + strings.Join(orderCols, ", ") + ") r"

	rows, err := pool.Query(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("captureR4TableRows(%s): %v", table, err)
	}
	defer rows.Close()

	var out []r4TableRow
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("captureR4TableRows(%s) scan: %v", table, err)
		}
		decoded, err := decodeStrictJSON([]byte(raw))
		if err != nil {
			t.Fatalf("captureR4TableRows(%s) decode: %v", table, err)
		}
		obj, ok := decoded.(map[string]any)
		if !ok {
			t.Fatalf("captureR4TableRows(%s): row_to_json returned %T", table, decoded)
		}
		pkParts := make([]string, len(pkColumns))
		for i, c := range pkColumns {
			pkParts[i] = fmt.Sprintf("%s=%v", c, obj[c])
		}
		cols := make(map[string]any, len(columns))
		for _, c := range columns {
			cols[c] = obj[c]
		}
		out = append(out, r4TableRow{Key: strings.Join(pkParts, ","), Columns: cols})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("captureR4TableRows(%s) rows: %v", table, err)
	}
	return out
}

func captureR4Probes(t *testing.T, probes *identifierExternalProbes) map[string]int64 {
	t.Helper()
	identifierInventoryPhase(t, "snapshot")
	out := map[string]int64{}
	if probes == nil {
		return out
	}
	if probes.ListenerProxy != nil {
		out["listener_requests"] = probes.ListenerProxy.totalRequests.Load()
		out["listener_sends"] = probes.ListenerProxy.sendRequests.Load()
	}
	if probes.BrokerFront != nil {
		out["broker_relays"] = probes.BrokerFront.RelayCount()
	}
	if probes.GitHubRequests != nil {
		out["github_requests"] = probes.GitHubRequests.Load()
	}
	if probes.AgentStreamStops != nil {
		out["agent_stream_stops"] = probes.AgentStreamStops.Load()
	}
	if probes.BlobStore != nil {
		out["blob_writes"] = int64(len(probes.BlobStore.Requests()))
	}
	if probes.NATSJetStream != nil {
		out["nats_stream_head"] = int64(streamHead(t, probes.NATSJetStream))
	}
	return out
}

func r4ProbeDelta(before, after map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(after))
	for k, av := range after {
		out[k] = av - before[k]
	}
	return out
}

// The before snapshot lives for one request only. After collection keeps changed rows and
// call/counter deltas, not the accumulated databases or any probe-reading closure.
type identifierInventoryEffectCapture struct {
	before  identifierEffectSnapshot
	failure *identifierRequestEffectDelta
	// hold is the hold of the suggestion outcome sweep the capture took, nil where it opened inside
	// another window's hold; readied is whether it readied its window itself, owed what the sweep had
	// yet to do then, or owedErr the read that failed (logSuggestionDrain).
	hold    *identifierSweepHold
	readied bool
	owed    identifierOwed
	owedErr error
	// readyAt is when the capture took the hold, from which the window's span counts, and bound the
	// span's bound (identifierWindowSpan).
	readyAt time.Time
	bound   time.Duration
	// readyReports counts the listener_ready reports the listener had logged at the before
	// snapshot (latestListenerReadyLog).
	readyReports int
	// presentedAt counts the requests the harness had sent to the stack's database at the before
	// snapshot, and linesAt is the output length of each process launched on it then, read together
	// (identifierAccessMarkOf): where the window's span opens (identifierAccessSpanOf).
	presentedAt int
	linesAt     []int
	// t is the case the capture runs in, which a hook stack's relay viewer fails where a frame
	// published before one of its snapshots reaches it after (identifierAgentRelay.reportLate).
	t identifierAgentRelayCase
	// logFrom is the length of the stack's Dispatch log at the before snapshot, from which the
	// window's read hand-backs are read (identifierReadHoldsOf).
	logFrom int
	// partitions is what the capture's settle did to give every project its meaning vector
	// partition before the window (settlePartitions).
	partitions identifierPartitionSettle
	// waits is how long the capture's settle held for each kind of work (identifierSettleWaits),
	// and kept what it read of the kept backlink counts' work (identifierKeptCountsSettle), which
	// its send-phases line notes beside capture-settle.
	waits identifierSettleWaits
	kept  *identifierKeptCountsSettle
	// wakes is where the window opened among the listener's sends and wake publishes, from which
	// the wakes its sends owe are awaited (awaitOwedWakes).
	wakes identifierWakeMark
	// termTotals is what identifierReadTermTotals read as the window opened, from which the
	// closing settle reads the term-statistics refreshes the request owes (stepWork).
	termTotals map[string]bool
}

// identifierWakeSettle is how long the notification stream and the listener's wake report lines
// stand still before an after snapshot is read (settleListenerWakes).
const identifierWakeSettle = 300 * time.Millisecond

// identifierOwedWakeBound bounds a wait for the agent wakes a stretch of a stack's sends owes
// (awaitOwedWakes). The listener reports each off its send route's answer, on a goroutine of its
// own, giving each publish attempt 2 s for the stream's acknowledgement and waiting 250 ms, then
// 500 ms, between attempts (wakeReportAttempt, wakeReportRetry: cmd/listener/wake.go:78-79 at W
// 6cece6d2, :32-33 at B d00d0711), so the bound covers three attempts with the waits between
// them (6.75 s) and leaves the rest for B's read of the session's Legion entry before its first
// (agentWakeProject). A window's wait takes no more than what is left of its span's bound.
const identifierOwedWakeBound = 10 * time.Second

// beginInventoryEffectCapture gives every project its meaning vector partition (settlePartitions),
// failing the case naming each project still without one, and readies a window bounded at bound
// (identifierWindowReadiness): it settles the stack and takes the hold of the suggestion outcome
// sweep on its database, which finishInventoryEffectCapture releases, and fails the case before
// its request where no hold is taken. Its settle waits out what comes due within the window's
// bound plus identifierReadyLeadMargin (identifierSettleReadyLead). A capture inside a window open
// on the database (windowOpenOnDatabase) settles alone, with no lead, under that window's hold. It
// then reads the before snapshot of one request's effects. A request introspects a broker token
// only where no Dispatch process holds the broker's answer (ciphertoken.AffirmativeCacheTTL), and
// reads the broker's metadata only where none holds its last read of it, so the snapshot waits
// until every earlier answer has left each cache (identifierBrokerCacheWait): each stack then asks
// the broker itself. The snapshot compares tables and reads readTables beside them uncompared.
func (s *identifierRoleStack) beginInventoryEffectCapture(t identifierAgentRelayCase, tables, readTables []string, introspects bool, bound time.Duration) identifierInventoryEffectCapture {
	caseCtx := identifierAgentRelayCaseContext(context.Background(), t)
	partitions, err := s.settlePartitions(caseCtx)
	if err != nil {
		t.Errorf("%s quiesce (inventory before request): %v", s.Role, err)
		return identifierInventoryEffectCapture{t: t, partitions: partitions, failure: identifierFailedEffects("before-quiesce", err)}
	}
	capture := identifierInventoryEffectCapture{t: t, partitions: partitions, bound: bound, waits: identifierSettleWaits{}, kept: &identifierKeptCountsSettle{}}
	stage := "before-hold"
	nested := s.windowOpenOnDatabase()
	readyLead := identifierSettleReadyLead(nested, bound)
	readiness := identifierWindowReadiness{
		nested: nested,
		settle: func(label string) error {
			ctx, cancel := context.WithTimeout(caseCtx, 120*time.Second)
			defer cancel()
			if err := s.quiesceResult(ctx, label, true, readyLead, capture.waits, capture.kept, false, nil); err != nil {
				stage = "before-quiesce"
				return err
			}
			return nil
		},
		hold: func(label string) (*identifierSweepHold, error) {
			return identifierTakeSweepHold(t, s.DatabaseURL, label)
		},
		owed: func() (identifierOwed, error) {
			ctx, cancel := context.WithTimeout(caseCtx, 120*time.Second)
			defer cancel()
			return s.suggestionsOwed(ctx)
		},
		logOwed: func(_ string, owed identifierOwed, err error) {
			capture.readied, capture.owed, capture.owedErr = true, owed, err
		},
		now: time.Now,
	}
	if capture.hold, capture.readyAt, err = readiness.ready("inventory before request"); err == nil {
		err = identifierHeldWindowRefusal("inventory before request", identifierSweepHeld(s.DatabaseURL))
	}
	if err != nil {
		if stage == "before-hold" {
			t.Errorf("%s: %v", s.Role, err)
		}
		capture.failure = identifierFailedEffects(stage, err)
		return capture
	}
	ctx, cancel := context.WithTimeout(caseCtx, 120*time.Second)
	defer cancel()
	if s.Probes != nil && s.Probes.BrokerFront != nil {
		if err := s.Probes.BrokerFront.awaitAnswerCaches(introspects); err != nil {
			capture.failure = identifierFailedEffects("before-snapshot", err)
			return capture
		}
	}
	if err := s.openCapture(ctx, &capture, tables, readTables); err != nil {
		capture.failure = identifierFailedEffects("before-snapshot", err)
		return capture
	}
	capture.presentedAt, capture.linesAt = identifierAccessMarkOf(s.DatabaseURL)
	capture.logFrom = len(s.Process.Output.String())
	return capture
}

// openCapture reads, as the capture's window opens, what its close starts from: the wakes its
// sends may owe (wakeMark), the listener_ready reports logged, the before snapshot of tables and
// readTables, and the projects holding term statistics (identifierReadTermTotals). The totals are
// read last, the read nearest the request, so they are what the request's related-item checks
// find.
func (s *identifierRoleStack) openCapture(ctx context.Context, capture *identifierInventoryEffectCapture, tables, readTables []string) error {
	capture.wakes = s.wakeMark()
	ready := s.listenerReadyReports()
	snap, err := captureEffectSnapshotResult(ctx, s.Pool, s.Probes, tables, true, readTables...)
	if err != nil {
		return err
	}
	capture.before, capture.readyReports = snap, ready
	capture.termTotals, err = identifierReadTermTotals(ctx, s.Pool)
	return err
}

// identifierClosingReadBound bounds closingSettle's reads, and its settle where that settle owes no
// term-statistics refresh, and, apart from them, the close's waits and reads after the settle that
// run on its context: not the wait for each table's access lines (identifierAccessLineBound).
const identifierClosingReadBound = 120 * time.Second

// closingSettle settles s's database before c's after snapshot (quiesceResult), waiting also for
// the work the request owes that only its window shows (stepWork), and adds to closing and kept
// what it waited for. Its reads are bounded at limit, and so is the settle unless it owes a
// refresh: a refresh is bounded at identifierTermStatsBound, as on every path, and the settle ends
// sooner once each owed refresh has committed or failed.
func (s *identifierRoleStack) closingSettle(caseCtx context.Context, c identifierInventoryEffectCapture, limit time.Duration, closing identifierSettleWaits, kept *identifierKeptCountsSettle) error {
	ctx, cancel := context.WithTimeout(caseCtx, limit)
	defer cancel()
	returned, err := identifierReadXact(ctx, s.Pool)
	if err != nil {
		return err
	}
	work, _, err := s.stepWork(ctx, identifierXactWindow{Before: c.before.XactEnd, After: returned}, c.termTotals, c.before.At)
	if err != nil {
		return err
	}
	settleCtx := ctx
	if work.termStats != nil {
		settleCtx = caseCtx
	}
	return s.quiesceResult(settleCtx, "inventory after request", true, 0, closing, kept, true, work)
}

// finishInventoryEffectCapture reads the after snapshot once Dispatch's work and the listener's
// wakes have settled, and answers the request's effects and the table guard's findings for the
// window (identifierTableGuard), with each write a compared table of identifierOwnRequestTables
// holds that is no own effect of a credential the window's requests presented
// (identifierOwnRequestRowChanges), a token table the case's own set (caseTables) compares judged
// here for its use alone, a compared people row whose change holds a sign-in refresh named on the
// delta (identifierSignInRefreshesOf), and each setting of identifierWindowSettings the stack's
// Dispatch process runs with (dispatchEnv) recorded on it, through which a value derived from one
// binds. A listener_ready report, which the listener publishes on its own schedule
// (cmd/listener/wake.go startListenerReadyReports) and no request causes, makes the capture a
// failure where it falls inside the window: the effects are then reported unexamined, never
// compared with it, and the guard's findings stand. A pass of a sweep no window may start inside
// (identifierWindowSweeps) that started from the capture's readying to its close fails the case,
// named (identifierSweepsStartedIn); the held lease keeps every compaction pass out
// (identifierIdleDuties), and the day's interval every maintenance pass
// (identifierQuietBackground). It also answers when the after snapshot, which closes the window,
// began, zero where none was read. It releases the hold the capture took once its gap has ended, or
// as it gives up before. The after snapshot reads tables and readTables as the before one did.
// Before the wakes settle, the window waits for each agent wake its sends owe to be published and
// acknowledged (awaitOwedWakes), for no longer than the span's bound leaves, and fails, named,
// where one is not; the delta then carries the window's wake publishes and the stored copies of
// each owed wake (identifierRequestEffectDelta.StoredWakes). The closing settle waits for no copy
// the listener holds for its session's own consumer: the capture waits for the wakes such copies
// owe after its closing snapshot, in its gap (heldWakeGap), fails t naming whatever else the gap
// holds (identifierWakeGapProblems), and carries the gap's wakes on the delta's held-wake log
// (identifierHeldWakeLog), which the comparisons read beside the window's own calls.
func (s *identifierRoleStack) finishInventoryEffectCapture(c identifierInventoryEffectCapture, caseTables, tables, readTables []string) (*identifierRequestEffectDelta, []string, time.Time) {
	if c.failure != nil {
		identifierReleaseSweepHold(c.t, c.hold)
		return c.failure, nil, time.Time{}
	}
	caseCtx := identifierAgentRelayCaseContext(context.Background(), c.t)
	// Inside the window a wait for the next listener_ready report could only bring it in. The
	// closing settle's time, each kind of work it found owed with how long, and what it read of the
	// kept backlink counts' work, which the window's own request gives them, are logged on a line
	// prefixed "closing-settle:".
	closing, kept := identifierSettleWaits{}, &identifierKeptCountsSettle{}
	began := time.Now()
	if err := s.closingSettle(caseCtx, c, identifierClosingReadBound, closing, kept); err != nil {
		identifierReleaseSweepHold(c.t, c.hold)
		return identifierFailedEffects("after-quiesce", err), nil, time.Time{}
	}
	if logger, ok := c.t.(interface{ Logf(string, ...any) }); ok {
		logger.Logf("closing-settle: role=%s case=%s waited=%s waits=[%s] %s", s.Role, c.t.Name(), time.Since(began).Round(time.Millisecond), closing, kept)
	}
	ctx, cancel := context.WithTimeout(caseCtx, identifierClosingReadBound)
	defer cancel()
	spanFrom := c.before.At
	if !c.readyAt.IsZero() {
		spanFrom = c.readyAt
	}
	owed, err := s.awaitOwedWakes(ctx, c.wakes, "", min(identifierOwedWakeBound, time.Until(spanFrom.Add(c.bound))))
	if err != nil {
		c.t.Errorf("%v", err)
		identifierReleaseSweepHold(c.t, c.hold)
		return identifierFailedEffects("owed-wake", err), nil, time.Time{}
	}
	if err := s.settleListenerWakes(ctx); err != nil {
		identifierReleaseSweepHold(c.t, c.hold)
		return identifierFailedEffects("wake-settle", err), nil, time.Time{}
	}
	var wakes []identifierWakePublish
	if s.wakesObserved() {
		wakes, _ = s.Probes.ListenerNATS.WakePublishes(c.wakes.wakes)
	}
	after, err := captureEffectSnapshotResult(ctx, s.Pool, s.Probes, tables, true, readTables...)
	if err != nil {
		identifierReleaseSweepHold(c.t, c.hold)
		return identifierFailedEffects("after-snapshot", err), nil, time.Time{}
	}
	closedAt, closed := after.At, time.Now()
	gap, err := s.heldWakeGap(ctx, c.before, after, tables, readTables)
	gapEnd := time.Now()
	identifierReleaseSweepHold(c.t, c.hold)
	if err != nil {
		c.t.Errorf("%s capture gap: %v", s.Role, err)
		return identifierFailedEffects("held-wake-gap", err), nil, closedAt
	}
	for _, problem := range identifierWakeGapProblems(gap) {
		c.t.Errorf("%s capture gap: %s", s.Role, problem)
	}
	var stored []identifierStoredWake
	if len(owed) > 0 {
		if stored, err = s.storedAgentWakes(ctx, slices.Sorted(maps.Keys(owed)), uint64(max(after.Probes["nats_stream_head"], 0))); err != nil {
			return identifierFailedEffects("stored-wakes", err), nil, closedAt
		}
	}
	guard := identifierTableGuard(c.before, after)
	window := identifierTimeWindow{Start: c.before.At, End: closed}
	opened := c.before.At
	if !c.readyAt.IsZero() {
		opened = c.readyAt
	}
	for _, sweep := range identifierSweepsStartedIn(identifierSweepPassesOn(s.DatabaseURL), identifierTimeWindow{Start: opened, End: window.End}) {
		c.t.Errorf("%s: %s", s.Role, sweep)
	}
	read := func() identifierAccessSpan {
		return identifierAccessSpanOf(identifierDatabaseKey(s.DatabaseURL), c.presentedAt, -1, c.linesAt)
	}
	var refreshes []string
	for _, table := range tables {
		if _, compared := after.Rows[table]; compared && identifierOwnRequestTables[table] {
			beforeRows, afterRows := identifierSnapshotRowsOf(c.before, table), identifierSnapshotRowsOf(after, table)
			owed := func(window []identifierPresentation) []string {
				return identifierAccessLinesOwed(table, window, beforeRows, afterRows)
			}
			span := identifierAwaitAccessSpan(read, owed, identifierAccessLineBound)
			guard = append(guard, identifierOwnRequestRowChanges(table, beforeRows, afterRows, span, window, slices.Contains(caseTables, table))...)
			if table == "people" {
				refreshes = identifierSignInRefreshesOf(beforeRows, afterRows, span, window)
			}
		}
	}
	if err := identifierListenerReadyInWindow(s.Role, c.readyReports, s.listenerReadyReports()); err != nil {
		return identifierFailedEffects("listener-ready-in-window", err), guard, closedAt
	}
	delta, err := identifierRequestEffectsDelta(c.before, after)
	if err != nil {
		return identifierFailedEffects("delta", err), guard, closedAt
	}
	delta.Endpoints, delta.SignInRefreshes = s.effectEndpoints(), refreshes
	delta.StoredWakes, delta.WakePublishes = stored, wakes
	if _, notifications := delta.Calls["nats"]; notifications {
		delta.Calls[identifierHeldWakeLog], delta.GapEnd = identifierHeldWakeCalls(gap.published), gapEnd
	}
	delta.Settings = map[string]string{}
	for _, name := range identifierWindowSettings {
		if value, ok := s.dispatchEnv[name]; ok {
			delta.Settings[name] = value
		}
	}
	delta.DispatchPIDs = s.dispatchPIDs()
	out := s.Process.Output.String()
	from := min(c.logFrom, len(out))
	delta.ReadHolds, delta.PriorReadHolds = identifierReadHoldsOf(out[from:]), identifierReadHoldsOf(out[:from])
	return delta, guard, closedAt
}

// heldWakeGap waits, after a capture's closing snapshot after, for the wakes s's listener owes for
// the copies it holds (awaitHeldWakes), and answers the gap: the stream messages stored since
// after, the wakes the wait named, the wake keys of the copies the window sent, and, where the wait
// named a wake or the stream moved, the probes, compared rows and calls the gap moved, read again as
// after read them. A stack with no notification stream has no gap.
func (s *identifierRoleStack) heldWakeGap(ctx context.Context, before, after identifierEffectSnapshot, tables, readTables []string) (identifierWakeGap, error) {
	if s.Probes == nil || s.Probes.NATSJetStream == nil {
		return identifierWakeGap{}, nil
	}
	held, err := s.awaitHeldWakes(ctx, r4WindowSettleBound)
	if err != nil {
		return identifierWakeGap{}, err
	}
	js := s.Probes.NATSJetStream
	from := uint64(max(after.Probes["nats_stream_head"], 0))
	sent, err := identifierStreamMessages(ctx, js, uint64(max(before.Probes["nats_stream_head"], 0)), from)
	if err != nil {
		return identifierWakeGap{}, err
	}
	info, err := js.StreamInfo(bus.Stream, natsgo.Context(ctx))
	if err != nil {
		return identifierWakeGap{}, fmt.Errorf("read the notification stream: %w", err)
	}
	gap := identifierWakeGap{named: identifierHeldWakeKeys(held), copies: identifierCopyWakeKeys(sent)}
	if len(gap.named) == 0 && info.State.LastSeq == from {
		return gap, nil
	}
	end, err := captureEffectSnapshotResult(ctx, s.Pool, s.Probes, tables, true, readTables...)
	if err != nil {
		return identifierWakeGap{}, err
	}
	moved, err := identifierRequestEffectsDelta(after, end)
	if err != nil {
		return identifierWakeGap{}, err
	}
	gap.probes, gap.rows, gap.calls = r4ProbeDelta(after.Probes, end.Probes), moved.Tables, moved.Calls
	gap.published, err = identifierStreamMessages(ctx, js, from, uint64(max(end.Probes["nats_stream_head"], 0)))
	return gap, err
}

// listenerReadyReports counts the listener_ready reports s's listener has logged.
func (s *identifierRoleStack) listenerReadyReports() int {
	if !s.runsListener() {
		return 0
	}
	count, _ := latestListenerReadyLog(s.Listener.Output.String())
	return count
}

// settleListenerWakes waits for the wakes a request owes: the listener reports an agent's wake off
// its send route's answer, on a goroutine of its own (cmd/listener/wake.go reportAgentWake and
// wakeReporter.report), and no Dispatch table records it, so quiesce does not wait for it. The
// wakes have settled once the notification stream's head and the listener's wake report lines
// have both stood still for identifierWakeSettle.
func (s *identifierRoleStack) settleListenerWakes(ctx context.Context) error {
	if !s.runsListener() || s.Probes == nil || s.Probes.NATSJetStream == nil {
		return nil
	}
	from := len(s.Listener.Output.String())
	state := func() (uint64, int, error) {
		info, err := s.Probes.NATSJetStream.StreamInfo(bus.Stream, natsgo.Context(ctx))
		if err != nil {
			return 0, 0, fmt.Errorf("read the notification stream: %w", err)
		}
		out := s.Listener.Output.String()
		return info.State.LastSeq, strings.Count(out[min(from, len(out)):], "legion wake report"), nil
	}
	head, lines, err := state()
	if err != nil {
		return err
	}
	deadline := time.Now().Add(10 * time.Second)
	still := time.Now()
	for time.Since(still) < identifierWakeSettle {
		if time.Now().After(deadline) {
			return fmt.Errorf("%s listener wakes still arriving after 10s (stream head %d, wake report lines %d)", s.Role, head, lines)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
		nextHead, nextLines, err := state()
		if err != nil {
			return err
		}
		if nextHead != head || nextLines != lines {
			head, lines, still = nextHead, nextLines, time.Now()
		}
	}
	return nil
}

// identifierWakeMark is where a stretch of a stack's work begins among the sends its listener
// answered and the wake report publishes its NATS proxy relayed.
type identifierWakeMark struct{ sends, wakes int }

// wakesObserved reports whether the stack runs a listener whose sends and wake publishes the
// harness's proxies record.
func (s *identifierRoleStack) wakesObserved() bool {
	return s.runsListener() && s.Probes != nil && s.Probes.ListenerProxy != nil && s.Probes.ListenerNATS != nil
}

func (s *identifierRoleStack) wakeMark() identifierWakeMark {
	if !s.wakesObserved() {
		return identifierWakeMark{}
	}
	return identifierWakeMark{sends: s.Probes.ListenerProxy.SendMark(), wakes: s.Probes.ListenerNATS.WakeMark()}
}

// awaitOwedWakes waits until each send the stack's listener answered since mark to a target session
// that owes the target's agent wake (identifierSendOwesWake) has that wake published on the shared
// wake subject and acknowledged by the stream's reply, as stored or as a duplicate of a copy stored
// before, and, where want names a session, until a send to want that owes its wake is among them. A
// send that names no target session, a role's, owes no agent wake. It answers how many wakes each
// target was owed. The wait wakes on each send the listener answers and each publish and reply the
// NATS proxy relays, for at most bound; a send answer that reads as neither of the listener's
// shapes, and a bound that passes first, fail, naming the stack.
func (s *identifierRoleStack) awaitOwedWakes(ctx context.Context, mark identifierWakeMark, want string, bound time.Duration) (map[string]int, error) {
	if !s.wakesObserved() {
		if want != "" {
			return nil, fmt.Errorf("%s runs no listener whose wakes the harness observes", s.Role)
		}
		return nil, nil
	}
	timer := time.NewTimer(max(bound, 0))
	defer timer.Stop()
	for {
		sends, sent := s.Probes.ListenerProxy.Sends(mark.sends)
		wakes, published := s.Probes.ListenerNATS.WakePublishes(mark.wakes)
		owed, total := map[string]int{}, 0
		for _, send := range sends {
			if send.Target == "" {
				continue
			}
			owes, err := identifierSendOwesWake(send.Status, send.Answer)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", s.Role, err)
			}
			if owes {
				owed[send.Target]++
				total++
			}
		}
		missing := identifierWakesUnacked(owed, wakes)
		if (want == "" || owed[want] > 0) && missing == 0 {
			if total == 0 {
				return nil, nil
			}
			return owed, nil
		}
		select {
		case <-sent:
		case <-published:
		case <-ctx.Done():
			return nil, fmt.Errorf("%s: awaiting the agent wakes its listener's sends owe: %w", s.Role, ctx.Err())
		case <-timer.C:
			if want != "" && owed[want] == 0 {
				return nil, fmt.Errorf("%s listener answered no send to the lapsed target that owes its wake within %s", s.Role, bound)
			}
			return nil, fmt.Errorf("%s listener had no wake report acknowledged for %d of the %d agent wakes its sends owed within %s", s.Role, missing, total, bound)
		}
	}
}

// identifierWakesUnacked is how many of the agent wakes owed, by target, no acknowledged publish of
// wakes answers: one on the shared wake subject of an agent report (identifierAgentWakeKind) of the
// target's session, which both builds publish (publishWakeReport, cmd/listener/wake.go:220-233 at W,
// storeWakeCopies :230-235 at B).
func identifierWakesUnacked(owed map[string]int, wakes []identifierWakePublish) int {
	acked := map[string]int{}
	for _, wake := range wakes {
		if wake.Subject == bus.LegionWakeTopic && wake.Kind == identifierAgentWakeKind && wake.acked() {
			acked[wake.Session]++
		}
	}
	missing := 0
	for session, n := range owed {
		missing += max(n-acked[session], 0)
	}
	return missing
}

// TestIdentifierWakesUnackedCountsTheBuildsAgentReport holds the owed-wake count
// (identifierWakesUnacked) to the agent report each build publishes: an acknowledged report of
// identifierAgentWakeKind on the shared wake subject answers its target's owed wake, as a duplicate
// too, and a report of the kind agent, which no build publishes, one of another kind, one the stream
// did not acknowledge, one it refused and one of another session answer none.
func TestIdentifierWakesUnackedCountsTheBuildsAgentReport(t *testing.T) {
	t.Parallel()
	acked := identifierWakePublish{Subject: bus.LegionWakeTopic, Kind: identifierAgentWakeKind, Session: "sess-a", Replied: true, Stream: bus.Stream, Seq: 7}
	for _, c := range []struct {
		name    string
		change  func(*identifierWakePublish)
		missing int
	}{
		{"an acknowledged agent report", func(*identifierWakePublish) {}, 0},
		{"a duplicate of a stored agent report", func(w *identifierWakePublish) { w.Duplicate = true }, 0},
		{"a report of the kind agent", func(w *identifierWakePublish) { w.Kind = "agent" }, 1},
		{"a followed topic's report", func(w *identifierWakePublish) { w.Kind = "followed_topic" }, 1},
		{"a report with no reply", func(w *identifierWakePublish) { w.Replied, w.Stream, w.Seq = false, "", 0 }, 1},
		{"a refused report", func(w *identifierWakePublish) { w.Stream, w.Seq, w.Error = "", 0, "refused" }, 1},
		{"another session's report", func(w *identifierWakePublish) { w.Session = "sess-b" }, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			wake := acked
			c.change(&wake)
			if missing := identifierWakesUnacked(map[string]int{"sess-a": 1}, []identifierWakePublish{wake}); missing != c.missing {
				t.Errorf("missing=%d, want %d", missing, c.missing)
			}
		})
	}
}

// storedAgentWakes is each message the notification stream holds at or below head on the shared
// wake subject whose Nats-Msg-Id is an agent wake key of one of sessions
// (legion.wake.agent.<session>.<dedupe key>, agentWakeID at B), read one after another with
// STREAM.MSG.GET and next_by_subj, as the listener reads a stored copy
// (bus.Client.NextStoredMessage).
func (s *identifierRoleStack) storedAgentWakes(ctx context.Context, sessions []string, head uint64) ([]identifierStoredWake, error) {
	if s.Probes == nil || s.Probes.NATSConn == nil {
		return nil, fmt.Errorf("%s has no NATS connection to read its stored wakes on", s.Role)
	}
	var out []identifierStoredWake
	for seq := uint64(1); seq <= head; {
		request, err := json.Marshal(struct {
			Seq     uint64 `json:"seq"`
			NextFor string `json:"next_by_subj"`
		}{seq, bus.LegionWakeTopic})
		if err != nil {
			return nil, err
		}
		reply, err := s.Probes.NATSConn.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+bus.Stream, request)
		if err != nil {
			return nil, fmt.Errorf("%s: read the stream's wake reports from sequence %d: %w", s.Role, seq, err)
		}
		var answer struct {
			Message *struct {
				Subject string `json:"subject"`
				Seq     uint64 `json:"seq"`
				Header  []byte `json:"hdrs"`
			} `json:"message"`
			Error *struct {
				Code        int    `json:"code"`
				Description string `json:"description"`
			} `json:"error"`
		}
		if err := json.Unmarshal(reply.Data, &answer); err != nil {
			return nil, fmt.Errorf("%s: decode the stream's wake report from sequence %d: %w", s.Role, seq, err)
		}
		if answer.Error != nil && answer.Error.Code == http.StatusNotFound {
			break
		}
		if answer.Error != nil || answer.Message == nil || answer.Message.Seq < seq {
			return nil, fmt.Errorf("%s: the stream answered no wake report from sequence %d (%+v)", s.Role, seq, answer.Error)
		}
		if answer.Message.Seq > head {
			break
		}
		msgID := identifierNATSHeaderValue(answer.Message.Header, "Nats-Msg-Id")
		if slices.ContainsFunc(sessions, func(session string) bool { return strings.HasPrefix(msgID, "legion.wake.agent."+session+".") }) {
			out = append(out, identifierStoredWake{Sequence: answer.Message.Seq, Subject: answer.Message.Subject, MsgID: msgID})
		}
		seq = answer.Message.Seq + 1
	}
	return out, nil
}

// effectEndpoints is, by call log, the host s's own stand-in answers that log's calls on, as
// Dispatch names it in each call (identifierRequestEffectDelta.Endpoints).
func (s *identifierRoleStack) effectEndpoints() map[string]string {
	out := map[string]string{}
	if s.Probes == nil {
		return out
	}
	add := func(log, raw string) {
		if u, err := url.Parse(raw); err == nil && u.Host != "" {
			out[log] = u.Host
		}
	}
	if s.Probes.ListenerProxy != nil {
		listener := s.Probes.ListenerProxy.URL()
		if s.Probes.ListenerURL != "" {
			listener = s.Probes.ListenerURL
		}
		add("listener", listener)
	}
	if s.Probes.BlobProxy != nil {
		add("blob", s.Probes.BlobProxy.URL())
	}
	if s.Probes.GitHubURL != "" {
		add("github", s.Probes.GitHubURL)
	}
	if s.Probes.BrokerFront != nil {
		add("broker", s.Probes.BrokerFront.URL())
		add("broker-introspection", s.Probes.BrokerFront.URL())
	}
	return out
}

func captureIdentifierProbeCalls(probes *identifierExternalProbes) map[string][]map[string]any {
	out := map[string][]map[string]any{}
	if probes == nil {
		return out
	}
	for _, proxy := range []struct {
		name string
		lp   *identifierListenerProxy
	}{{"listener", probes.ListenerProxy}, {"blob", probes.BlobProxy}} {
		if lp := proxy.lp; lp != nil {
			lp.mu.Lock()
			out[proxy.name] = make([]map[string]any, 0, len(lp.inventoryCalls))
			for i := range lp.inventoryCalls {
				call := &lp.inventoryCalls[i]
				out[proxy.name] = append(out[proxy.name], identifierProbeCall(call.Method, call.Path, call.Status, call.Request))
				call.Request = nil
			}
			lp.mu.Unlock()
		}
	}
	if bf := probes.BrokerFront; bf != nil {
		bf.mu.Lock()
		for name, calls := range map[string][]brokerRelayCall{"broker": bf.calls, "broker-introspection": bf.introspectionCalls} {
			out[name] = make([]map[string]any, 0, len(calls))
			for i := range calls {
				call := &calls[i]
				out[name] = append(out[name], identifierProbeCall(call.Method, call.Path, call.Status, call.Request))
				call.Request = nil
			}
		}
		bf.mu.Unlock()
	}
	if probes.GitHubRequests != nil {
		probes.githubMu.Lock()
		out["github"] = make([]map[string]any, 0, len(probes.githubCalls))
		for i := range probes.githubCalls {
			call := &probes.githubCalls[i]
			entry := identifierProbeCall(call.Method, call.Path, call.Status, call.Request)
			if call.Answered != "" {
				entry["answered_token"] = call.Answered
			}
			if call.Granted != 0 {
				entry["answered_grant"] = call.Granted
			}
			out["github"] = append(out["github"], entry)
			call.Request = nil
		}
		probes.githubMu.Unlock()
	}
	if probes.AgentStreamStops != nil {
		probes.agentStreamMu.Lock()
		out["agent-stream"] = append([]map[string]any{}, probes.agentStreamFrames...)
		probes.agentStreamMu.Unlock()
	}
	if probes.AgentRelay != nil {
		out["agent-relay"] = probes.AgentRelay.calls()
	}
	return out
}

// captureIdentifierMintedTokens is, by token, each mint probes' GitHub front logged an answer to
// (githubProxyCall.Answered), with the installation its path names, the time the front received it
// and the expiry the answer carried (identifierMintedToken); nil where probes have no GitHub log.
func captureIdentifierMintedTokens(probes *identifierExternalProbes) map[string][]identifierMintedToken {
	if probes == nil || probes.GitHubRequests == nil {
		return nil
	}
	probes.githubMu.Lock()
	defer probes.githubMu.Unlock()
	out := map[string][]identifierMintedToken{}
	for _, call := range probes.githubCalls {
		if call.Answered != "" {
			out[call.Answered] = append(out[call.Answered], identifierMintedToken{
				Installation: identifierMintInstallation(call.Path), Minted: call.Connection.Received, Expires: call.Expires,
			})
		}
	}
	return out
}

// idRefEffectCapture is on while a complete-mode run captures each request's effects, which its
// refusal-build comparisons of W with B and with H compare: a stand-in keeps a call's whole request
// only while it is on, so a run that compares no effects keeps no request bodies.
var idRefEffectCapture atomic.Bool

// identifierEffectRequest is request while effects are captured (idRefEffectCapture), and nil
// otherwise.
func identifierEffectRequest(request *identifierCapturedRequest) *identifierCapturedRequest {
	if idRefEffectCapture.Load() {
		return request
	}
	return nil
}

// TestIdentifierCaptureGapCarriesTheHeldCopyWake holds a capture's gap after its closing snapshot
// to the comparisons it reaches. The closing settle waits for every message of the listener's
// durable but the copies it holds for their sessions' own consumers (identifierDurableBusy), whose
// wakes the gap waits for. A wake inside the window fails W-to-B naming the window's notifications,
// where the same wake on B's held-wake log, W's empty, passes under WB-29 alone. B's and H's gap
// wakes pair by identity and compare whole under rule (2b) of the wake reports: an envelope that
// differs, a missing or extra wake, or a wake of another identity fails. A time a gap's wake
// carries binds to the span from its window's start to its gap's end, and to no later time; a time
// in the gap on a window's own notification, row or access line still fails.
func TestIdentifierCaptureGapCarriesTheHeldCopyWake(t *testing.T) {
	t.Parallel()
	const session, trace = "r4p-bc-ok-0", "0123456789abcdef0123456789abcdef"
	key := "legion.wake.agent." + session + ".dispatch-7"
	report := map[string]any{"kind": identifierAgentWakeKind, "session": session}

	t.Run("closing-settle-leaves-held-copies", func(t *testing.T) {
		for _, tc := range []struct {
			name                string
			pending, ackPending uint64
			held                int
			busy                bool
		}{
			{"held copies alone", 0, 2, 2, false},
			{"an unacknowledged message beside the held copies", 0, 3, 2, true},
			{"an undelivered message", 1, 0, 0, true},
			{"held copies outside a closing settle", 0, 2, 0, true},
		} {
			if busy := identifierDurableBusy(tc.pending, tc.ackPending, tc.held); busy != tc.busy {
				t.Errorf("%s: busy=%t, want %t", tc.name, busy, tc.busy)
			}
		}
	})

	t.Run("gap-wake-under-WB-29", func(t *testing.T) {
		copyNote := func() map[string]any {
			return wtobFxOutboxNote(1, 7, contracts.AgentTopicPrefix+session, "agent", "{}")
		}
		build := func(bWindow, bGap []map[string]any) identifierWToBCase {
			w := wtobFxDelta(wtobFxLWin, nil, map[string][]map[string]any{"nats": {copyNote()}, identifierHeldWakeLog: {}}, map[string]int64{"nats_stream_head": 1})
			b := wtobFxDelta(wtobFxRWin, nil, map[string][]map[string]any{"nats": append([]map[string]any{copyNote()}, bWindow...), identifierHeldWakeLog: bGap},
				map[string]int64{"nats_stream_head": int64(1 + len(bWindow))})
			return identifierWToBCase{Mode: compareWToB, CaseID: "refusal-build/r15-post-api-v1-broadcasts-session-ids/ordinary", Answer: "answer",
				W: wtobFxAnswer(http.MethodPost, http.StatusCreated, "{}", nil, w, nil), B: wtobFxAnswer(http.MethodPost, http.StatusCreated, "{}", nil, b, nil)}
		}
		inWindow := identifierTestWake(key, trace, report)
		inWindow["stream"], inWindow["sequence"] = wtobFxNotificationStream, json.Number("2")
		res := wtobFxEffects(compareWToB, build([]map[string]any{inWindow}, []map[string]any{}), wtobWB15Answer, wtobWB29Answer)
		if res.Equal || !strings.Contains(strings.Join(res.Differences, "; "), "effect:nats") {
			t.Fatalf("a wake inside the capture's window must fail W-to-B naming it: %v", res.Differences)
		}
		t.Logf("must-fail control, the wake inside the window: %v", res.Differences)
		gap := build(nil, []map[string]any{identifierTestWake(key, trace, report)})
		wtobFxExpect(t, "the wake in the capture's gap under WB-29", true, wtobFxEffects(compareWToB, gap, wtobWB15Answer, wtobWB29Answer))
		wtobFxExpect(t, "the wake in the capture's gap with no list entry", false, wtobFxEffects(compareWToB, gap))
	})

	t.Run("gap-wakes-pair-by-identity-B-to-H", func(t *testing.T) {
		const other = "r4p-bc-ok-1"
		otherKey := "legion.wake.agent." + other + ".dispatch-7"
		otherReport := map[string]any{"kind": identifierAgentWakeKind, "session": other}
		compare := func(b, h []map[string]any) identifierComparisonResult {
			delta := func(win identifierTimeWindow, gap []map[string]any) *identifierRequestEffectDelta {
				return wtobFxDelta(win, nil, map[string][]map[string]any{"nats": {}, identifierHeldWakeLog: gap}, nil)
			}
			return wtobFxCompare(compareBToH, wtobFxNeutral(delta(wtobFxLWin, b), nil), wtobFxNeutral(delta(wtobFxRWin, h), nil), identifierWToBRules{}, nil)
		}
		const hTrace = "fedcba9876543210fedcba9876543210"
		bWake, hWake := identifierTestWake(key, trace, report), identifierTestWake(key, hTrace, report)
		bOther := identifierTestWake(otherKey, "00112233445566778899aabbccddeeff", otherReport)
		hOther := identifierTestWake(otherKey, "ffeeddccbbaa99887766554433221100", otherReport)
		if res := compare([]map[string]any{bWake}, []map[string]any{hWake}); !res.Equal {
			t.Fatalf("B's and H's gap wakes of one identity must compare equal once their draws bind: %v", res.Differences)
		}
		if res := compare([]map[string]any{bWake, bOther}, []map[string]any{hOther, hWake}); !res.Equal {
			t.Fatalf("two wakes of other identities in another order must pair by identity: %v", res.Differences)
		}
		kept := maps.Clone(report)
		kept["kept"] = true
		for name, h := range map[string][]map[string]any{
			"an envelope that differs":   {identifierTestWake(key, hTrace, kept)},
			"a missing wake":             {},
			"an extra wake":              {hWake, hOther},
			"a wake of another identity": {identifierTestWake(key, hTrace, map[string]any{"kind": identifierAgentWakeKind, "session": session, "role": "reviewer"})},
		} {
			if res := compare([]map[string]any{bWake}, h); res.Equal {
				t.Errorf("%s: B's gap wake against H's must fail", name)
			}
		}
	})

	t.Run("gap-times-bind-to-the-gap-alone", func(t *testing.T) {
		timedWake := func(at time.Time) map[string]any {
			text, err := json.Marshal(map[string]any{"kind": identifierAgentWakeKind, "session": session, "at": at.UnixMilli()})
			if err != nil {
				t.Fatal(err)
			}
			event := identifierKeyedEventID(key)
			env, err := json.Marshal(map[string]any{"event_id": event, "source_event_id": event, "dedupe_key": key, "trace_id": trace, "source": "legion",
				"issued_at": at.UnixMilli(), "payload": string(text)})
			if err != nil {
				t.Fatal(err)
			}
			return map[string]any{"subject": identifierSharedWakeSubject, "headers": map[string]any{"Nats-Msg-Id": []any{key}}, "data": identifierEffectPayload(env)}
		}
		bGapEnd, hGapEnd := wtobFxLWin.End.Add(10*time.Second), wtobFxRWin.End.Add(10*time.Second)
		compare := func(log string, bAt, hAt time.Time, gaps bool) identifierComparisonResult {
			delta := func(win identifierTimeWindow, at, gapEnd time.Time) *identifierRequestEffectDelta {
				call := timedWake(at)
				calls := map[string][]map[string]any{"nats": {}, identifierHeldWakeLog: {}}
				probes := map[string]int64{"nats_stream_head": 0}
				if log == "nats" {
					call["stream"], call["sequence"] = wtobFxNotificationStream, json.Number("1")
					probes["nats_stream_head"] = 1
				}
				calls[log] = []map[string]any{call}
				d := wtobFxDelta(win, nil, calls, probes)
				if gaps {
					d.GapEnd = gapEnd
				}
				return d
			}
			return wtobFxCompare(compareBToH, wtobFxNeutral(delta(wtobFxLWin, bAt, bGapEnd), nil), wtobFxNeutral(delta(wtobFxRWin, hAt, hGapEnd), nil), identifierWToBRules{}, nil)
		}
		named := func(res identifierComparisonResult, path string) bool {
			for _, d := range res.Differences {
				if strings.HasPrefix(d, path) && strings.Contains(d, "outside the capture window") {
					return true
				}
			}
			return false
		}
		inGap := func(win identifierTimeWindow) time.Time { return win.End.Add(7 * time.Second) }
		if res := compare(identifierHeldWakeLog, inGap(wtobFxLWin), inGap(wtobFxRWin), true); !res.Equal {
			t.Fatalf("gap wakes whose times fall in their gaps must compare equal: %v", res.Differences)
		}
		for name, res := range map[string]identifierComparisonResult{
			"a held-wake time after its gap's end":                compare(identifierHeldWakeLog, inGap(wtobFxLWin), hGapEnd.Add(3*time.Second), true),
			"a held-wake time in a gap no end was recorded for":   compare(identifierHeldWakeLog, inGap(wtobFxLWin), inGap(wtobFxRWin), false),
			"a notification of the window with a time in the gap": compare("nats", inGap(wtobFxLWin), inGap(wtobFxRWin), true),
		} {
			if res.Equal {
				t.Errorf("%s must fail", name)
				continue
			}
			t.Logf("must-fail control, %s: %v", name, res.Differences)
		}
		if res := compare(identifierHeldWakeLog, inGap(wtobFxLWin), hGapEnd.Add(3*time.Second), true); !named(res, "effect:held-wake-calls[0]") {
			t.Errorf("a held-wake time after its gap's end must fail naming the call's time: %v", res.Differences)
		}
		if res := compare("nats", inGap(wtobFxLWin), inGap(wtobFxRWin), true); !named(res, "effect:nats-calls[0]") {
			t.Errorf("a notification of the window with a time in the gap must fail naming the call's time: %v", res.Differences)
		}
		if res := compare("nats", wtobFxLWin.Start.Add(time.Second), wtobFxRWin.Start.Add(time.Second), true); !res.Equal {
			t.Errorf("a notification of the window with a time in the window must compare equal: %v", res.Differences)
		}

		row := func(win identifierTimeWindow, at time.Time, gaps bool) *identifierRequestEffectDelta {
			d := wtobFxDelta(win, map[string][]r4TableRow{"messages": {wtobFxRow("id=m-1", "added", nil, map[string]any{"id": "m-1", "created_at": at.UTC().Format(time.RFC3339Nano)})}},
				map[string][]map[string]any{"nats": {}, identifierHeldWakeLog: {}}, nil)
			if gaps {
				d.GapEnd = win.End.Add(10 * time.Second)
			}
			return d
		}
		rows := func(bAt, hAt time.Time) identifierComparisonResult {
			return wtobFxCompare(compareBToH, wtobFxNeutral(row(wtobFxLWin, bAt, true), nil), wtobFxNeutral(row(wtobFxRWin, hAt, true), nil), identifierWToBRules{}, nil)
		}
		if res := rows(wtobFxLWin.Start.Add(time.Second), wtobFxRWin.Start.Add(time.Second)); !res.Equal {
			t.Errorf("a row the window wrote with a time in the window must compare equal: %v", res.Differences)
		}
		if res := rows(inGap(wtobFxLWin), inGap(wtobFxRWin)); res.Equal || !strings.Contains(strings.Join(res.Differences, "; "), "table:messages") {
			t.Errorf("a row the window wrote with a time in the gap must fail naming the row: %v", res.Differences)
		} else {
			t.Logf("must-fail control, a row with a time in the gap: %v", res.Differences)
		}

		access := func(bAt, hAt time.Time) identifierComparisonResult {
			observe := func(win identifierTimeWindow, at time.Time) r4Observation {
				return r4Observation{Window: win, Answers: map[string]identifierObservedAnswer{}, Tables: map[string][]r4TableRow{}, Probes: map[string]int64{},
					Logs: map[string][]r4LogEntry{"access": {wtobFxLogLine("INFO", identifierAccessLogMessage, "time", at.UTC().Format(time.RFC3339Nano))}}}
			}
			return compareR4ObservationsUnrecorded(observe(wtobFxLWin, bAt), observe(wtobFxRWin, hAt), r4ComparisonConfig{Mode: compareBToH,
				LogTimestampAttrs: map[string]identifierTimestampBinding{"access.time": {SourceColumn: "slog.time"}}})
		}
		if res := access(wtobFxLWin.Start.Add(time.Second), wtobFxRWin.Start.Add(time.Second)); !res.Equal {
			t.Errorf("an access line in the window must compare equal: %v", res.Differences)
		}
		if res := access(inGap(wtobFxLWin), inGap(wtobFxRWin)); res.Equal || !strings.Contains(strings.Join(res.Differences, "; "), "log:access[0].time") {
			t.Errorf("an access line with a time in the gap must fail naming its time: %v", res.Differences)
		} else {
			t.Logf("must-fail control, an access line with a time in the gap: %v", res.Differences)
		}
	})
}
