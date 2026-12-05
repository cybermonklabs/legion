package fault_test

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
)

// checkFault checks the recorded fields and that callers can still read the
// outside error, without testing the formatting of that outside system.
func checkFault(t *testing.T, got *fault.Error, boundary fault.Boundary, op fault.Op, class fault.Class, code string, cause error) {
	t.Helper()
	if got == nil || got.Boundary != boundary || got.Op != op || got.Class != class || got.Code != code {
		t.Fatalf("classification of %v = %+v, want %s/%s %s (%s)", cause, got, boundary, op, class, code)
	}
	if cause != nil && !errors.Is(got, cause) {
		t.Errorf("%v does not unwrap to %v", got, cause)
	}
}

// TestAnErrorNoPolicyKnowsIsTransientAndRecordedUnknown also checks that a
// wrapped classification retains its original cause.
func TestAnErrorNoPolicyKnowsIsTransientAndRecordedUnknown(t *testing.T) {
	t.Parallel()
	cause := errors.New("the test's outside error")
	got := fault.Unknown(fault.PostgresBoundary, fault.ClaimWrite, cause)
	checkFault(t, got, fault.PostgresBoundary, fault.ClaimWrite, fault.Transient, "unknown", cause)
	outer := fmt.Errorf("outer: %w", errors.Join(errors.New("another error"), got))
	if !errors.Is(outer, cause) {
		t.Fatalf("could not read the original cause from %v", outer)
	}
	checkPostgres(t, fault.ClaimWrite, cause, fault.Transient, "unknown")
	checkFault(t, fault.ProcError(fault.ProcSignal, cause), fault.ProcBoundary, fault.ProcSignal, fault.Transient, "unknown", cause)
	checkFault(t, fault.ProviderTurn(0, "unrecognized", cause), fault.ProviderBoundary, fault.Turn, fault.Transient, "unknown", cause)
	for _, row := range []struct {
		class fault.Class
		name  string
	}{{0, ""}, {fault.Transient, "transient"}, {fault.Permanent, "permanent"}, {fault.CallerFault, "caller_fault"}, {fault.Gone, "gone"}} {
		if got := row.class.String(); got != row.name {
			t.Errorf("Class(%d).String() = %q, want %q", row.class, got, row.name)
		}
	}
}

// TestTheBackoffDoublesFromOneSecondToSixtyFour holds the zero-based schedule
// for transaction, startup and outbox retries.
func TestTheBackoffDoublesFromOneSecondToSixtyFour(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ attempt, seconds int }{
		{math.MinInt, 1}, {-1, 1}, {0, 1}, {1, 2}, {2, 4}, {3, 8}, {4, 16}, {5, 32}, {6, 64}, {7, 64}, {40, 64}, {math.MaxInt, 64},
	} {
		if got := fault.Backoff(row.attempt); got != time.Duration(row.seconds)*time.Second {
			t.Errorf("Backoff(%d) = %s, want %ds", row.attempt, got, row.seconds)
		}
	}
}

// TestEveryPolicyOperationNamesItsRecipient walks the inventory, checking
// completeness as well as the recorded class and destination of each entry.
func TestEveryPolicyOperationNamesItsRecipient(t *testing.T) {
	t.Parallel()
	want := map[fault.Op]struct {
		boundary  fault.Boundary
		recipient fault.Recipient
	}{
		fault.StoreOpen:                      {fault.PostgresBoundary, fault.Log},
		fault.Transact:                       {fault.PostgresBoundary, fault.Controller},
		fault.ClaimWrite:                     {fault.PostgresBoundary, fault.Architect},
		fault.SchemaProbe:                    {fault.PostgresBoundary, fault.Controller},
		fault.SessionStoreRepair:             {fault.PostgresBoundary, fault.Controller},
		fault.ProcRead:                       {fault.ProcBoundary, fault.Log},
		fault.ProcScan:                       {fault.ProcBoundary, fault.Log},
		fault.ProcAlive:                      {fault.ProcBoundary, fault.Log},
		fault.ProcSignal:                     {fault.ProcBoundary, fault.Log},
		fault.Turn:                           {fault.ProviderBoundary, fault.Architect},
		fault.DispatchStatus:                 {fault.DispatchBoundary, fault.Architect},
		fault.DispatchStatusAt:               {fault.DispatchBoundary, fault.Log},
		fault.DispatchChildStatusRefusal:     {fault.DispatchBoundary, fault.Architect},
		fault.DispatchMessage:                {fault.DispatchBoundary, fault.Architect},
		fault.DispatchRelease:                {fault.DispatchBoundary, fault.Architect},
		fault.DispatchDesignGates:            {fault.DispatchBoundary, fault.Architect},
		fault.DispatchRoleHolders:            {fault.DispatchBoundary, fault.Architect},
		fault.DispatchRecord:                 {fault.DispatchBoundary, fault.Architect},
		fault.DispatchPlan:                   {fault.DispatchBoundary, fault.Architect},
		fault.DispatchArtifact:               {fault.DispatchBoundary, fault.Architect},
		fault.DispatchReach:                  {fault.DispatchBoundary, fault.Controller},
		fault.DispatchCatchUp:                {fault.DispatchBoundary, fault.Architect},
		fault.DispatchTransport:              {fault.DispatchBoundary, fault.Controller},
		fault.DispatchRead:                   {fault.DispatchBoundary, fault.Architect},
		fault.DispatchIssueRow:               {fault.DispatchBoundary, fault.Architect},
		fault.DispatchHandoff:                {fault.DispatchBoundary, fault.Architect},
		fault.DispatchRoute:                  {fault.DispatchBoundary, fault.Architect},
		fault.DispatchChanges:                {fault.DispatchBoundary, fault.Architect},
		fault.DispatchReviews:                {fault.DispatchBoundary, fault.Architect},
		fault.DispatchArtifactToken:          {fault.DispatchBoundary, fault.Architect},
		fault.DispatchUploadOver:             {fault.DispatchBoundary, fault.Architect},
		fault.DispatchCloseWait:              {fault.DispatchBoundary, fault.Log},
		fault.DispatchClaimHeld:              {fault.DispatchBoundary, fault.Architect},
		fault.DispatchClaimContended:         {fault.DispatchBoundary, fault.Architect},
		fault.GitHubREST:                     {fault.GitHubBoundary, fault.Architect},
		fault.GitHubApp:                      {fault.GitHubBoundary, fault.Controller},
		fault.GitHubExchange:                 {fault.GitHubBoundary, fault.Controller},
		fault.GitHubInstallation:             {fault.GitHubBoundary, fault.Controller},
		fault.GitHubOwnInstallation:          {fault.GitHubBoundary, fault.Controller},
		fault.GitHubInstallationRepositories: {fault.GitHubBoundary, fault.Controller},
		fault.GitHubCoreCounter:              {fault.GitHubBoundary, fault.Controller},
		fault.GitHubInstallationCoreCounter:  {fault.GitHubBoundary, fault.Controller},
		fault.GitHubPullRequest:              {fault.GitHubBoundary, fault.Architect},
		fault.GitHubHandoffPullRequest:       {fault.GitHubBoundary, fault.Architect},
		fault.GitHubRepository:               {fault.GitHubBoundary, fault.Controller},
		fault.GitHubRateLimit:                {fault.GitHubBoundary, fault.Controller},
		fault.GitHubRepositoryLimit:          {fault.GitHubBoundary, fault.Controller},
		fault.GitHubReviewBody:               {fault.GitHubBoundary, fault.Architect},
		fault.GitHubReviewPermission:         {fault.GitHubBoundary, fault.Architect},
		fault.GitHubBranchRead:               {fault.GitHubBoundary, fault.Architect},
		fault.GitHubBranchCreate:             {fault.GitHubBoundary, fault.Architect},
		fault.GitHubBranchMove:               {fault.GitHubBoundary, fault.Architect},
		fault.GitHubBranchMerge:              {fault.GitHubBoundary, fault.Architect},
		fault.GitHubBaseRules:                {fault.GitHubBoundary, fault.Architect},
		fault.GitHubArchive:                  {fault.GitHubBoundary, fault.Controller},
		fault.GitHubVisibility:               {fault.GitHubBoundary, fault.Controller},
		fault.GitHubForkRepository:           {fault.GitHubBoundary, fault.Log},
		fault.GitHubCacheStore:               {fault.GitHubBoundary, fault.Log},
		fault.ReviewsAtCompletion:            {fault.GitHubBoundary, fault.Architect},
		fault.BrokerRefusal:                  {fault.BrokerBoundary, fault.Controller},
		fault.BrokerRoute:                    {fault.BrokerBoundary, fault.Controller},
		fault.BrokerLogin:                    {fault.BrokerBoundary, fault.Controller},
		fault.BrokerEnroll:                   {fault.BrokerBoundary, fault.Controller},
		fault.BrokerRevoke:                   {fault.BrokerBoundary, fault.Controller},
		fault.BrokerProof:                    {fault.BrokerBoundary, fault.Log},
		fault.BrokerRead:                     {fault.BrokerBoundary, fault.Controller},
		fault.BrokerRegisterPodSession:       {fault.BrokerBoundary, fault.Controller},
		fault.BrokerReleasePodSessions:       {fault.BrokerBoundary, fault.Controller},
		fault.BrokerRateLimit:                {fault.BrokerBoundary, fault.Log},
		fault.BrokerRouteUnavailable:         {fault.BrokerBoundary, fault.Log},
		fault.BrokerTokenExpired:             {fault.BrokerBoundary, fault.Controller},
		fault.BrokerRegistrar:                {fault.BrokerBoundary, fault.Controller},
		fault.BrokerTradeOp:                  {fault.BrokerBoundary, fault.Controller},
		fault.BucketPackRead:                 {fault.BucketBoundary, fault.Log},
		fault.BucketRead:                     {fault.BucketBoundary, fault.Log},
		fault.BucketCreate:                   {fault.BucketBoundary, fault.Log},
		fault.BucketCacheIdentity:            {fault.BucketBoundary, fault.Log},
		fault.DaemonSuccess:                  {fault.DaemonAPIBoundary, fault.Log},
		fault.DaemonRead:                     {fault.DaemonAPIBoundary, fault.Log},
		fault.DaemonSuspend:                  {fault.DaemonAPIBoundary, fault.Log},
		fault.DaemonControllerSecret:         {fault.DaemonAPIBoundary, fault.Log},
		fault.DaemonOperatorToken:            {fault.DaemonAPIBoundary, fault.Log},
		fault.KubeSandboxCreate:              {fault.KubernetesBoundary, fault.Architect},
		fault.KubeSandboxGet:                 {fault.KubernetesBoundary, fault.Architect},
		fault.KubeSandboxList:                {fault.KubernetesBoundary, fault.Controller},
		fault.KubeSandboxUpdate:              {fault.KubernetesBoundary, fault.Architect},
		fault.KubeSandboxDelete:              {fault.KubernetesBoundary, fault.Architect},
		fault.KubeSandboxPatch:               {fault.KubernetesBoundary, fault.Architect},
		fault.KubePodCreate:                  {fault.KubernetesBoundary, fault.Architect},
		fault.KubePodGet:                     {fault.KubernetesBoundary, fault.Architect},
		fault.KubePodList:                    {fault.KubernetesBoundary, fault.Controller},
		fault.KubePodUpdate:                  {fault.KubernetesBoundary, fault.Architect},
		fault.KubePodDelete:                  {fault.KubernetesBoundary, fault.Architect},
		fault.KubeSecretCreate:               {fault.KubernetesBoundary, fault.Architect},
		fault.KubeSecretGet:                  {fault.KubernetesBoundary, fault.Architect},
		fault.KubeSecretUpdate:               {fault.KubernetesBoundary, fault.Architect},
		fault.KubeSecretDelete:               {fault.KubernetesBoundary, fault.Architect},
		fault.KubeSecretUpsert:               {fault.KubernetesBoundary, fault.Architect},
		fault.KubeServiceCreate:              {fault.KubernetesBoundary, fault.Architect},
		fault.KubeServiceGet:                 {fault.KubernetesBoundary, fault.Architect},
		fault.KubeServiceList:                {fault.KubernetesBoundary, fault.Controller},
		fault.KubeServiceUpdate:              {fault.KubernetesBoundary, fault.Architect},
		fault.KubeServiceDelete:              {fault.KubernetesBoundary, fault.Architect},
		fault.KubePVCCreate:                  {fault.KubernetesBoundary, fault.Architect},
		fault.KubePVCGet:                     {fault.KubernetesBoundary, fault.Architect},
		fault.KubePVCUpdate:                  {fault.KubernetesBoundary, fault.Architect},
		fault.KubePVCDelete:                  {fault.KubernetesBoundary, fault.Architect},
		fault.KubeWatch:                      {fault.KubernetesBoundary, fault.Controller},
		fault.KubeResend:                     {fault.KubernetesBoundary, fault.Architect},
		fault.KubeGetCRD:                     {fault.KubernetesBoundary, fault.Log},
		fault.KubeGetControllerDeployment:    {fault.KubernetesBoundary, fault.Log},
		fault.KubeProbeCreate:                {fault.KubernetesBoundary, fault.Log},
		fault.KubeProbeGet:                   {fault.KubernetesBoundary, fault.Log},
		fault.KubeProbeDelete:                {fault.KubernetesBoundary, fault.Log},
		fault.KubeProbePodLog:                {fault.KubernetesBoundary, fault.Log},
		fault.NATSConnect:                    {fault.NATSBoundary, fault.Log},
		fault.NATSServiceAuth:                {fault.NATSBoundary, fault.Log},
		fault.NATSAsync:                      {fault.NATSBoundary, fault.Log},
		fault.NATSStreamGet:                  {fault.NATSBoundary, fault.Controller},
		fault.NATSConsumerGet:                {fault.NATSBoundary, fault.Controller},
		fault.NATSConsumerDelete:             {fault.NATSBoundary, fault.Controller},
		fault.NATSMessageGet:                 {fault.NATSBoundary, fault.Controller},
		fault.NATSAckProgress:                {fault.NATSBoundary, fault.Controller},
		fault.EnvoyPublish:                   {fault.EnvoyBoundary, fault.Architect},
		fault.EnvoyPublishKept:               {fault.EnvoyBoundary, fault.Architect},
		fault.EnvoyStatePublish:              {fault.EnvoyBoundary, fault.Controller},
		fault.EnvoyRegistrationGet:           {fault.EnvoyBoundary, fault.Architect},
		fault.EnvoyRegistrationDelete:        {fault.EnvoyBoundary, fault.Architect},
		fault.EnvoyRoleLookup:                {fault.EnvoyBoundary, fault.Architect},
		fault.EnvoyControllerProbe:           {fault.EnvoyBoundary, fault.Controller},
	}
	for _, operation := range fault.Operations() {
		expected, ok := want[operation.Op]
		if !ok {
			t.Errorf("unexpected or duplicate operation %s/%s", operation.Boundary, operation.Op)
			continue
		}
		delete(want, operation.Op)
		if expected.boundary != operation.Boundary || expected.recipient != operation.Recipient {
			t.Errorf("operation %s is %s/%s, want %s/%s", operation.Op, operation.Boundary, operation.Recipient, expected.boundary, expected.recipient)
		}
		if len(operation.Known) == 0 {
			t.Errorf("operation %s lists no known error", operation.Op)
		}
		seen := map[string]bool{}
		for _, row := range operation.Known {
			if row.Input == "" || seen[row.Input] || row.Class.String() == "" {
				t.Errorf("operation %s has an invalid or repeated error row: %+v", operation.Op, row)
			}
			seen[row.Input] = true
		}
		if operation.Op == fault.KubeResend {
			rows := []fault.KnownError{
				{Input: "admission_denied", Class: fault.Permanent},
				{Input: "408, 429 or 500 and above without a reason", Class: fault.Transient},
				{Input: "TooManyRequests", Class: fault.Transient},
				{Input: "InternalError", Class: fault.Transient},
				{Input: "ServerTimeout", Class: fault.Transient},
				{Input: "Timeout", Class: fault.Transient},
				{Input: "ServiceUnavailable", Class: fault.Transient},
				{Input: "403 Forbidden", Class: fault.Permanent},
				{Input: "404 NotFound", Class: fault.Gone},
				{Input: "409 Conflict", Class: fault.Permanent},
				{Input: "AlreadyExists", Class: fault.Permanent},
				{Input: "422 Invalid", Class: fault.CallerFault},
			}
			if len(operation.Known) != len(rows) {
				t.Errorf("operation %s lists %d errors, want %d", operation.Op, len(operation.Known), len(rows))
			}
			for _, row := range rows {
				if !slices.Contains(operation.Known, row) {
					t.Errorf("operation %s does not list %s as %s", operation.Op, row.Input, row.Class)
				}
			}
		}
	}
	for op := range want {
		t.Errorf("inventory is missing operation %s", op)
	}
}
