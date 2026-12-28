#!/usr/bin/env bash
set -euo pipefail
mode=${1:?verification mode}
base=${2:?published base commit}
tree=${3:?expected product tree}
[[ $(git rev-parse HEAD) == "$base" ]]
git update-index --refresh
git diff --exit-code HEAD
git apply --index "$RT_INPUTS/candidate.patch"
actual=$(git write-tree)
printf 'PRODUCT_TREE %s\n' "$actual"
[[ $actual == "$tree" ]]

root=$PWD
api=$root/packages/envoy/internal/dispatch/api
report=$(mktemp)

check_going_api() {
    local expression=$1 rc=0 missing=0
    shift
    go test -json -count=1 -timeout=240s -run "$expression" ./internal/dispatch/api >"$report" || rc=$?
    jq -r 'select(.Action == "output" or .Action == "build-output") | .Output // empty | rtrimstr("\n")' "$report"
    jq -r 'select(.Test and (.Action == "pass" or .Action == "fail" or .Action == "skip")) | "CASE \(.Action) \(.Test)"' "$report"
    printf 'TEST_EXIT %d\n' "$rc"
    bash scripts/database-skips.sh --report "$report" --package github.com/sjawhar/envoy/internal/dispatch/api -run="${expression%%/*}" || missing=1
    for name in "$@"; do
        if ! jq -e -s --arg name "$name" 'any(.[]; .Action == "pass" and .Test == $name)' "$report" >/dev/null; then
            printf 'EXPECTED_PASS_MISSING %s\n' "$name"
            missing=1
        fi
    done
    (( rc == 0 && missing == 0 ))
}

case $mode in
api|api-access)
    cp "$RT_INPUTS/limits55.go" "$api/w8_worker_limits_test.go"
    cp "$RT_INPUTS/boundary55.go" "$api/w8_worker_boundary_test.go"
    cp "$RT_INPUTS/locks.go" "$api/w8_cross_project_locks_test.go"
    cd "$root/packages/envoy"
    roots=(
        TestWorkerSourceBudgetAtRelease TestWorkerBoundBeforeAuthentication TestCrossLocks55 TestWitness55Token
        TestWorkerProjectReadTracksReleasedRelations TestWorkerSourceBudgetReservesBeforeConcurrentRelease
        TestWorkerBoundsUnauthenticatedFramesDuringAuthenticatedClaim TestWorkerPublicationKeepsTheCurrentTokenBoundary
        TestWorkerKeepsTwoLiveRunsBoundToTheirOwners
        TestCommandWireRelease TestCommandHistoryLockOrder TestCommandFirstSourceDuringHistory TestCommandPersonalReadGrant
        TestCommandTokenReviewKeepsItsRelationshipView TestCommandInheritedPriorityApprovalTransfersTokenAuthority
        TestCommandTokenReviewRefusesAHiddenPriorityZeroSource TestCommandUnixWriteRechecksSourceAfterTargetLockWait
        TestCommandUnixPlanRechecksPriorSourceBeforePublication TestE4PlanAuthorityHidesAnExistingPrivateBlocker
        TestCommandUnixPlanTracksTargetsBeforeReturningFieldValues TestShortCardWithdrawsMidAnswerAnItemItsModelWasGivenAndItsReaderLost
        TestS7PrivateWorkerTLSApprovedWriteRequiresProjectAccess TestS7PrivateWorkerTLSRevokedPublication
        TestSignedInCommandApprovalAndUndo TestSignedInWorkerRevisesSpec TestJ1AuthenticatedPlannerSplitRequiresAllChildren
        TestCommandDirectUndoKeepsTheLaterWriter TestTheGoingCatalogueIsMountedOnTheServedTable TestReadTypeGrantsNothing
        TestShortCardDoesNotReplayRevokedCitations
        TestWorkerSessionPublication TestAStaleOwnerWritesNothing
        TestAgentSocketReplaysRosterAcrossHeartbeatsButNotLostRows TestAgentSocketDistinguishesEmptyAndPrivateCutRosterHistory
        TestCommandStopRequiresAuthorityAtCommit TestCommandStopAfterCommit TestCommandWithdrawalAtRelease
        TestCommandDocumentOwnerHeldThroughSend TestCommandRetirementBeforePlanSend TestCommandDocumentUndoUsesActualEditSource
        TestCommandHistoryUsesOwnerAndNewestTurn TestCommandTransferUsesFreshApproval TestCommandStalledClient
        TestS7PrivateWorkerTLSReplyRequiresVisibleEvidence
    )
    release_control=()
    if [[ $mode == api-access ]]; then
        cp "$RT_INPUTS/target_orders_test.go" "$api/target_orders_test.go"
        roots+=(
            TestCommandTargetWriterOrders
            TestTokenStartedGoingChildReviewChecksInheritedPriority TestTokenStartedGoingReparentReviewChecksInheritedPriority
            TestTokenStartedGoingPriorityClearReviewChecksInheritedPriority TestGoingPlanKeepsInheritedPriorityWithoutItsHiddenSource
            TestKeptGoingReviewRefusalsHideEachIssueMadePrivate TestKeptGoingReviewRefusalDoesNotTellAHiddenIssueFromAMissingOne
            TestGoingPriorityWalkRequiresItsDeclaredOwnerRule
            TestInheritedPriorityApprovalTransfersTheGrant TestAPlansPriorityRefusalNamesNoHiddenSource
            TestShortCardSweptRunNeverAuthorizesBufferedFrames
        )
        release_control+=(TestCommandWireRelease/resume-after-send)
    fi
    pattern=$(IFS='|'; printf '%s' "${roots[*]}")
    outcome=0
    check_going_api "^($pattern)$" "${roots[@]}" \
        TestWorkerProjectReadTracksReleasedRelations/tls/parent TestWorkerProjectReadTracksReleasedRelations/unix/parent \
        TestCommandUnixPlanTracksTargetsBeforeReturningFieldValues/live \
        TestCommandUnixPlanTracksTargetsBeforeReturningFieldValues/withdrawn "${release_control[@]}" || outcome=1
    check_going_api '^(TestWitness55Evidence)$/^(live_takeover|takeover|replay|related|related_list)$' \
        TestWitness55Evidence/live_takeover TestWitness55Evidence/takeover TestWitness55Evidence/replay \
        TestWitness55Evidence/related TestWitness55Evidence/related_list || outcome=1
    mv "$api/w8_worker_boundary_test.go" "$report.tls.go"
    cp "$RT_INPUTS/visibility55.go" "$api/w8_worker_boundary_test.go"
    check_going_api '^(TestWitness55Evidence)$' TestWitness55Evidence/live_takeover TestWitness55Evidence/takeover TestWitness55Evidence/replay || outcome=1
    go test -count=1 -v -run '^(TestASplitIsBuiltFromJudgments|TestALowConfidenceJudgmentAsksAndBuildsNoRow)$' ./internal/dispatch/goingjudge || outcome=1
    exit "$outcome"
    ;;
claim-control)
    cd "$root/packages/envoy"
    check_going_api '^(TestCommandWireRelease)$/^resume-after-send$' TestCommandWireRelease/resume-after-send
    ;;
structural)
    cd "$root/packages/envoy"
    check_going_api '^(TestSignedInWorkerRevisesSpec)$/^(direct|structural|structural_later|structural_suggestion|structural_revision)$' \
        TestSignedInWorkerRevisesSpec/direct TestSignedInWorkerRevisesSpec/structural \
        TestSignedInWorkerRevisesSpec/structural_later TestSignedInWorkerRevisesSpec/structural_suggestion \
        TestSignedInWorkerRevisesSpec/structural_revision
    ;;
journey|journey-revision)
    cp "$RT_INPUTS/browser_test.go" "$api/command_real_browser_test.go"
    cp "$RT_INPUTS/mount_test.go" "$api/command_real_mount_test.go"
    cp "$RT_INPUTS/command-browser.cjs" "$root/packages/dispatch/command-browser.cjs"
    /work/bin/rt-npm-cache bun install --frozen-lockfile
    (cd "$root/packages/dispatch" && bun run build:contracts && bun run build:web && bun run test:web web/src/features/going/CommandPanel.test.tsx)
    cd "$root/packages/envoy"
    COMMAND_WEB="$root/packages/dispatch" check_going_api '^(TestCommandRealBrowser)$' TestCommandRealBrowser
    if [[ $mode == journey-revision ]]; then
        check_going_api '^(TestSignedInWorkerRevisesSpec)$/^(direct|structural|structural_later|structural_suggestion|structural_revision)$' \
            TestSignedInWorkerRevisesSpec/direct TestSignedInWorkerRevisesSpec/structural \
            TestSignedInWorkerRevisesSpec/structural_later TestSignedInWorkerRevisesSpec/structural_suggestion \
            TestSignedInWorkerRevisesSpec/structural_revision
        contract="$root/packages/contracts/schemas/dispatch-openapi-v2"
        openapi=$(mktemp)
        go run ./cmd/dispatch openapi --version 2 --out "$openapi"
        jq -e --slurpfile path "$contract/paths/%2Fapi%2Fv2%2Fgoing-runs%2F%7Bid%7D%2Fplan-revisions.json" \
            --slurpfile input "$contract/components/schemas/GoingRevisionInput.json" \
            '.paths["/api/v2/going-runs/{id}/plan-revisions"] == $path[0]
             and .components.schemas.GoingRevisionInput == $input[0]' "$openapi"
    fi
    ;;
worker)
    cd "$root/packages/envoy"
    go test -v -count=1 -run '^(TestEveryCallBoundsRequestAndAnswerFrames|TestAFramePastItsLimitIsRefusedAtItsHeader)$' ./going/agentwire
    go test -v -count=1 -run '^(TestConfigCheckWorkerListener|TestS7PrivateWorkerSettings|TestSettingsSubcommandPrintsEveryRow)$' ./cmd/dispatch
    go test -tags multiprocess -v -count=1 -timeout=240s -run '^(TestStopCancelsAStreamInFlight|TestTheAgentHoldsNoSecret|TestAStuckOrPanickingRunStopsOnlyTheAgent|TestS7SharedUserCanReadTheServerCanary)$' ./cmd/dispatch
    go run ./cmd/dispatch openapi --check
    GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -o /work/tmp/dispatch-darwin ./cmd/dispatch
    python3 -c 'import struct; f=open("/work/tmp/dispatch-darwin","rb"); sig,cpu=struct.unpack("<II", f.read(8)); assert (sig,cpu)==(0xfeedfacf,0x0100000c); print("Mach-O 64 arm64")'
    ;;
*)
    printf 'Unknown mode %s\n' "$mode" >&2
    exit 2
    ;;
esac
