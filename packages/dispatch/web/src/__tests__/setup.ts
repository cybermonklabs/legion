// The DOM this file's imports read is registered by `register-dom.ts`, the preload before this
// one: Bun's preload list is the one order that holds, and an import written first inside a file
// is not (`register-dom.ts` and package.json's `test:web` script say why).
//
// Testing Library has one 5,000 ms wait budget, on either clock. On the real clock the
// wrapper refuses to start near the row's guard; on a fake clock Testing Library advances
// time itself and the wrapper does not read the real-clock deadline.
//
// A row that holds a fake clock reads production periods. On the real clock, registered timer
// periods are held past the row's guard unless the row sets them. Periods used only to compare
// elapsed time keep their production values on both clocks.
//
// Clock-moving web unit test files
// This is the source inventory of test files that move a clock, directly or through a helper.
// A row that waits for a product period or retry slot must move a clock, so the list includes
// every such file, even when the row is checking that nothing happens before the period.
// - web/src/__tests__/ask-card.test.tsx
// - web/src/__tests__/client.test.ts
// - web/src/__tests__/event-feed-socket.test.tsx
// - web/src/__tests__/first-screen-replaced-entries.test.tsx
// - web/src/__tests__/product-period-inventory.test.ts
// - web/src/__tests__/responsive-shell.test.tsx
// - web/src/__tests__/search-tier-route.test.tsx
// - web/src/__tests__/testing-library-fake-timers.test.tsx
// - web/src/api/client.test.ts
// - web/src/api/corrected-post-families.test.ts
// - web/src/api/corrected-post-messages.test.ts
// - web/src/api/corrected-post-versions.test.ts
// - web/src/api/inbox-counts-refresh.test.ts
// - web/src/api/issue-map.test.ts
// - web/src/api/issue-summary-refresh.test.ts
// - web/src/api/live-socket.test.ts
// - web/src/api/query-client.test.ts
// - web/src/api/query-refresh.test.ts
// - web/src/api/read-bound.test.ts
// - web/src/app-sign-out.other-tab.test.tsx
// - web/src/app-sign-out.test.tsx
// - web/src/app.test.tsx
// - web/src/components/AnchoredPanel.test.tsx
// - web/src/components/ControlRow.test.tsx
// - web/src/components/CopyButton.test.tsx
// - web/src/components/DataTable.test.tsx
// - web/src/components/MultiSelect.test.tsx
// - web/src/components/Pill.test.tsx
// - web/src/components/SelectionBar.test.tsx
// - web/src/components/TableShell.test.tsx
// - web/src/components/focus-hand-off-inventory.test.tsx
// - web/src/components/focus-place.test.ts
// - web/src/components/scroll-box-names.test.tsx
// - web/src/components/useScrollEnds.test.tsx
// - web/src/draft-matrix.sign-in.test.tsx
// - web/src/features/agent-view/AgentConversationPage.test.tsx
// - web/src/features/agent-view/AgentThread.refs.test.tsx
// - web/src/features/agent-view/MountedLiveViews.test.tsx
// - web/src/features/agent-view/SessionSettings.test.tsx
// - web/src/features/agent-view/live-views.test.ts
// - web/src/features/agent-view/use-live-follow.test.tsx
// - web/src/features/agent-view/use-session-switch.test.ts
// - web/src/features/agent-view/useAgentStream.test.tsx
// - web/src/features/agents/AgentsPage.test.tsx
// - web/src/features/agents/BroadcastPage.test.tsx
// - web/src/features/agents/agent-groups.test.ts
// - web/src/features/agents/broadcast-queue.test.ts
// - web/src/features/agents/draft-matrix.agents-row.test.tsx
// - web/src/features/agents/pins.test.ts
// - web/src/features/architecture/ArchitecturePage.test.tsx
// - web/src/features/architecture/logic/architecture-model.test.ts
// - web/src/features/artifacts/ArtifactHeader.test.tsx
// - web/src/features/artifacts/ArtifactUpload.stopped.test.tsx
// - web/src/features/artifacts/ArtifactsTab.test.tsx
// - web/src/features/artifacts/DocumentWayBack.test.tsx
// - web/src/features/ask-body/AskHeader.test.tsx
// - web/src/features/conversation/ConversationTab.test.tsx
// - web/src/features/conversation/MentionComposer.test.tsx
// - web/src/features/conversation/MentionField.test.tsx
// - web/src/features/conversation/conversation-comments.test.ts
// - web/src/features/conversation/delivery.test.ts
// - web/src/features/conversation/draft-matrix.docked.test.tsx
// - web/src/features/conversation/draft-matrix.edit.test.tsx
// - web/src/features/conversation/draft-matrix.inline-reply.test.tsx
// - web/src/features/conversation/draft-matrix.issue-page-outline.test.tsx
// - web/src/features/conversation/draft-matrix.issue-page.test.tsx
// - web/src/features/conversation/draft-matrix.phone-thread.test.tsx
// - web/src/features/conversation/held-sends.address.test.ts
// - web/src/features/conversation/held-sends.test.ts
// - web/src/features/conversation/near-cards.test.tsx
// - web/src/features/credentials/CredentialRequestsSection.test.tsx
// - web/src/features/credentials/MachineLoginPage.test.tsx
// - web/src/features/credentials/MachineLoginsSection.test.tsx
// - web/src/features/credentials/RevocableList.test.tsx
// - web/src/features/dashboard/ThreadItem.test.tsx
// - web/src/features/dashboard/draft-matrix.thread-item.test.tsx
// - web/src/features/delivery/DeliveryPage.test.tsx
// - web/src/features/delivery/DeliverySettingsForm.test.tsx
// - web/src/features/delivery/PRList.test.tsx
// - web/src/features/delivery/SessionGroupsEditor.test.tsx
// - web/src/features/delivery/SourceFreshness.test.tsx
// - web/src/features/doc/ApprovalChip.test.tsx
// - web/src/features/doc/DocumentInsertions.test.tsx
// - web/src/features/doc/DocumentRefPicker.test.tsx
// - web/src/features/doc/ProofDocument.admission.test.tsx
// - web/src/features/doc/ProofDocument.requirement-coverage.test.tsx
// - web/src/features/doc/ProofDocument.spec-marks.test.tsx
// - web/src/features/doc/ProofDocument.test.tsx
// - web/src/features/doc/VersionView.test.tsx
// - web/src/features/doc/connection.test.ts
// - web/src/features/doc/document-references.test.tsx
// - web/src/features/doc/pending-waiter.test.ts
// - web/src/features/doc/refocus-when-settled.test.ts
// - web/src/features/doc/scroll-block.test.ts
// - web/src/features/document/DocumentPage.test.tsx
// - web/src/features/inbox/ApprovalRequestReview.test.tsx
// - web/src/features/inbox/AskCard.stopped-writes.test.tsx
// - web/src/features/inbox/AskCard.test.tsx
// - web/src/features/inbox/AskRecipients.stopped-writes.test.tsx
// - web/src/features/inbox/AskRecipients.test.tsx
// - web/src/features/inbox/AskThread.test.tsx
// - web/src/features/inbox/BlockedOnYou.test.tsx
// - web/src/features/inbox/ComposeDialog.test.tsx
// - web/src/features/inbox/DeclineControl.test.tsx
// - web/src/features/inbox/DefinePopover.test.tsx
// - web/src/features/inbox/Inbox.no-broker.test.tsx
// - web/src/features/inbox/Inbox.reading-view.test.tsx
// - web/src/features/inbox/Inbox.test.tsx
// - web/src/features/inbox/PaneDocument.test.tsx
// - web/src/features/inbox/ReadingPane.test.tsx
// - web/src/features/inbox/ThreadPane.test.tsx
// - web/src/features/inbox/define-write.test.ts
// - web/src/features/inbox/dismiss.test.tsx
// - web/src/features/inbox/draft-matrix.message-box.test.tsx
// - web/src/features/inbox/draft-matrix.thread-box.test.tsx
// - web/src/features/inbox/inbox-counts.test.ts
// - web/src/features/inbox/inbox-send-hold.test.tsx
// - web/src/features/inbox/mark-all.test.tsx
// - web/src/features/inbox/motion-hold.test.tsx
// - web/src/features/inbox/pane-placement.test.ts
// - web/src/features/inbox/read-state.test.tsx
// - web/src/features/inbox/useAskAnswerForm.test.tsx
// - web/src/features/inbox/useAskHandOn.test.tsx
// - web/src/features/inbox/useAskSnooze.test.tsx
// - web/src/features/inbox/useInboxThreadRows.test.tsx
// - web/src/features/issue-map/IssueMap.test.tsx
// - web/src/features/issue-page/ChoiceSwapRange.test.tsx
// - web/src/features/issue-page/DecisionActions.test.tsx
// - web/src/features/issue-page/HistoryHandoff.test.tsx
// - web/src/features/issue-page/IssueClaimControl.test.tsx
// - web/src/features/issue-page/IssueCollaboratorList.test.tsx
// - web/src/features/issue-page/IssueComposer.test.tsx
// - web/src/features/issue-page/IssueHeader.test.tsx
// - web/src/features/issue-page/IssueHistory.test.tsx
// - web/src/features/issue-page/IssueMargin.test.tsx
// - web/src/features/issue-page/IssueReadMark.test.tsx
// - web/src/features/issue-page/IssueTree.test.tsx
// - web/src/features/issue-page/NodeRow.drawn.test.tsx
// - web/src/features/issue-page/StagedDocument.test.tsx
// - web/src/features/issue-page/clamp-measurer.test.tsx
// - web/src/features/issue-page/details-focus-keeper.test.tsx
// - web/src/features/issue-page/details-more.test.tsx
// - web/src/features/issue-page/focus-keeper.test.tsx
// - web/src/features/issue-page/handoff-body-loader.test.ts
// - web/src/features/issue-page/margin-reads.test.tsx
// - web/src/features/issue-page/node-references/NodeReferences.test.tsx
// - web/src/features/issue-page/one-line.test.ts
// - web/src/features/issue-page/outline-reads.test.tsx
// - web/src/features/issue-page/outline-writer.test.tsx
// - web/src/features/issue-page/referenced-by-page.test.tsx
// - web/src/features/issue-page/row-tab-stops.test.tsx
// - web/src/features/issue-page/shared-writes.test.ts
// - web/src/features/issue-page/slots/stage.test.tsx
// - web/src/features/issue-page/spec-filter/SpecFilterBody.drawn.test.tsx
// - web/src/features/issue-page/threads/ThreadRecord.test.tsx
// - web/src/features/issue-page/threads/ThreadsView.live.test.tsx
// - web/src/features/issue-page/threads/ThreadsView.test.tsx
// - web/src/features/issue-page/threads/thread-lookup.test.ts
// - web/src/features/issue-page/useIssueTree.test.tsx
// - web/src/features/issue-page/verification-filter/VerificationFilterBody.drawn.test.tsx
// - web/src/features/issue/AssigneeControl.test.tsx
// - web/src/features/issue/ChildrenTab.test.tsx
// - web/src/features/issue/ClaimChip.test.tsx
// - web/src/features/issue/CreateIssueDialog.test.tsx
// - web/src/features/issue/DecisionsPanel.test.tsx
// - web/src/features/issue/DueDateControl.test.tsx
// - web/src/features/issue/GitHubLink.test.tsx
// - web/src/features/issue/IssueComponentsLine.test.tsx
// - web/src/features/issue/IssueHeader.test.tsx
// - web/src/features/issue/IssuePage.test.tsx
// - web/src/features/issue/PriorityControl.test.tsx
// - web/src/features/issue/RelatedItems.test.tsx
// - web/src/features/issue/issue-field-writes.test.tsx
// - web/src/features/issue/issue-writes.test.tsx
// - web/src/features/issue/parent-status/status-writers.test.tsx
// - web/src/features/issue/parent-status/useParentStatusMove.test.tsx
// - web/src/features/issue/pin-write.test.ts
// - web/src/features/issue/useIssueComponents.test.tsx
// - web/src/features/issue/useIssueFieldWrite.test.tsx
// - web/src/features/machines/machine-model.test.ts
// - web/src/features/margin/DecisionCard.test.tsx
// - web/src/features/margin/Margin.arriving.test.tsx
// - web/src/features/margin/Margin.landing.test.tsx
// - web/src/features/margin/Margin.test.tsx
// - web/src/features/margin/MentionComposer.margin.test.tsx
// - web/src/features/margin/PinnedTab.test.tsx
// - web/src/features/margin/ThreadCard.test.tsx
// - web/src/features/margin/ThreadList.test.tsx
// - web/src/features/margin/draft-matrix.margin.test.tsx
// - web/src/features/margin/useMarginItems.test.ts
// - web/src/features/margin/useMarginSheet.back.test.tsx
// - web/src/features/priorities/InPlaceField.test.tsx
// - web/src/features/priorities/IssuePriorityLine.test.tsx
// - web/src/features/priorities/PrioritiesPage.test.tsx
// - web/src/features/priorities/PriorityDescription.test.tsx
// - web/src/features/priorities/PriorityPage.test.tsx
// - web/src/features/priorities/priority-writes.test.ts
// - web/src/features/project/DocumentList.test.tsx
// - web/src/features/project/IssueBoard.test.tsx
// - web/src/features/project/IssuesTable.test.tsx
// - web/src/features/project/issues-table-action-storage.test.ts
// - web/src/features/refs/AgentName.test.tsx
// - web/src/features/refs/MarkdownBody.test.tsx
// - web/src/features/refs/MarkdownPreview.edges.test.tsx
// - web/src/features/refs/RefPreview.test.tsx
// - web/src/features/refs/Timestamp.test.tsx
// - web/src/features/refs/Unfurl.test.tsx
// - web/src/features/refs/agent-registry.test.tsx
// - web/src/features/refs/markdown-surfaces.test.tsx
// - web/src/features/refs/mermaid-diagrams.test.tsx
// - web/src/features/refs/question-map-load.test.tsx
// - web/src/features/refs/reference-read-ledger.test.ts
// - web/src/features/refs/reference-target.test.ts
// - web/src/features/refs/useRefPicker.test.tsx
// - web/src/features/search/NewIssueOffer.test.tsx
// - web/src/features/search/SearchPalette.test.tsx
// - web/src/features/search/SendToAgentOffer.test.tsx
// - web/src/features/search/opened-hits.test.ts
// - web/src/features/settings/AgentTokensSection.test.tsx
// - web/src/features/settings/ArchitectureSourcesSection.test.tsx
// - web/src/features/settings/LegionDaemonsSection.test.tsx
// - web/src/features/settings/ProjectsSection.test.tsx
// - web/src/features/shell/DeploymentResilience.test.tsx
// - web/src/features/shell/ViewportAnchor.test.tsx
// - web/src/features/shell/keymap.test.ts
// - web/src/features/shell/sign-in-channel.test.ts
// - web/src/features/shell/useDwell.test.tsx
// - web/src/features/shell/useQueriesOnScreen.test.ts
// - web/src/features/steps/StepsTab.test.tsx
// - web/src/features/steps/steps-refresh.test.tsx
// - web/src/features/threads/SelectedWordsBar.test.tsx
// - web/src/features/threads/thread-message-write.test.ts
// - web/src/features/threads/useMarkThreadRead.test.tsx
// - web/src/features/writes/KeptWrites.test.tsx
// - web/src/features/writes/PendingWritesIndicator.test.tsx
// - web/src/features/writes/kept-files.test.ts
// - web/src/features/writes/keyed-write.test.ts
// - web/src/features/writes/useKeyedWrite.test.tsx
// - web/src/features/writes/useSendMarkOnce.test.ts
// - web/src/features/writes/write-storage.test.ts
// - web/src/features/writes/write-store.test.ts
// - web/src/hooks/useSettled.test.ts
// - web/src/lib/browser-timings.test.ts
// - web/src/lib/first-screen-remounted.test.ts
// - web/src/lib/first-screen-scrolled.test.ts
// - web/src/lib/periods.test.ts
// - web/src/lib/send-key.test.ts
// - web/src/lib/timing-bound.test.ts
// End clock-moving web unit test files.

import { afterAll, afterEach, beforeEach, expect, jest } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { timeLeft } from "@legion/test-fixtures/wait";
import { configure, getConfig } from "@testing-library/react";
// happy-dom has no IndexedDB; the store of a document's unsent edits (`@legion/proof-editor`'s
// `pending-edits.ts`) runs on this in-memory one, which keeps IndexedDB's transaction ordering.
import "fake-indexeddb/auto";
import { notifyManager } from "@tanstack/react-query";
import { resetPageGoing } from "../api/client";
import { setDispatchOrigins } from "../api/origins";
import { resetReadHolds } from "../api/query-client";
import { resetReachability } from "../api/reachability";
import { resetFormRefusals } from "../features/doc/form-refusals";
import { resetWhereThePageLeftIt } from "../features/doc/readers-place";
import { resetAnswerDrafts } from "../features/inbox/answer-drafts";
import { resetDraftStorage } from "../features/inbox/draft-store";
import { resetReplyDrafts } from "../features/inbox/reply-drafts";
import { resetPinState } from "../features/issue/pin-write";
import { resetRowReferenceReadings } from "../features/issue-page/row-references";
import { resetTimestampTick } from "../features/refs/Timestamp";
import { resetOpenedHits } from "../features/search/opened-hits";
import { resetQuotes } from "../features/threads/quote-reply";
import { resetWriteStorage } from "../features/writes/write-storage";
import { type Writes, watchWriteStores } from "../features/writes/write-store";
import { holdPeriodsInertForTests, resetPeriodsForTests } from "../lib/periods";
import { themeTokenDeclarations } from "../theme/built-css-tokens";
import {
  failOnActMessages,
  installActMessageRecorder,
  restoreQuietConsoleError,
} from "./act-warnings";
import { reportableJestDomMatchers } from "./jest-dom-matchers";
import { forgetTestAnswers, requestsThatReachedNetwork } from "./network";
import { resetRouteAnswers } from "./send-answers";
import { failOnRealClockProductTimers } from "./timer-crossings";

holdPeriodsInertForTests(() => !jest.isFakeTimers());

// The DOM assertions (`toBeInTheDocument`, `toHaveAttribute`, `toHaveFocus`, …): one matcher that
// says what it asks for and prints the element it read when it fails, in place of a hand-written
// read of an attribute compared with `toBe`. `jest-dom.d.ts` declares them for `bun:test`, and
// `jest-dom-matchers.ts` gives them the matcher context they build that message with, which
// `expect.extend` does not hand them in a form they can read.
expect.extend(reportableJestDomMatchers());

// Testing Library reads a global `jest` to tell whether fake timers are installed:
// `jestFakeTimersAreEnabled` (@testing-library/dom@10.4.1, dist/@testing-library/dom.esm.js:171)
// begins `if (typeof jest !== 'undefined' && jest !== null)`. Bun's `jest` is a module binding
// from `bun:test` and no global, so without this line every `waitFor` and `findBy*` under
// `jest.useFakeTimers()` takes the real-clock path and polls timers the test is holding still:
// a wait whose node is already there passes by its first synchronous check, and a wait that
// needs the clock to move can never end. That is what dispatch://INFRA-983 measured on a 2-core
// pod, where four of its files fail 16 tests without this line; on the pod this line was written
// in, nothing discriminates it, so `testing-library-fake-timers.test.tsx` holds it in place by
// asserting the global rather than by timing a wait, and says so.
(globalThis as unknown as { jest: typeof jest }).jest = jest;

// The command's --timeout is a real-clock guard. The row-deadline preload reserves a
// margin before it and runs last so its mark follows the clock restore below. Bun does
// not stop an async row body that hits its guard. Refusing to start a wait or user action
// near the deadline lets the row fail at that operation rather than continuing into other
// rows. `asyncWrapper` still runs React Testing Library's wrapper, which leaves React's act
// environment for the wait and drains the microtasks it left.
const WAIT_BUDGET_MS = 5_000;
// A wait that starts with less than half its budget left can run past the row guard.
const REFUSE_BELOW_MS = WAIT_BUDGET_MS / 2;
const reactAsyncWrapper = getConfig().asyncWrapper;
configure({
  asyncUtilTimeout: WAIT_BUDGET_MS,
  asyncWrapper: (wait) => {
    if (jest.isFakeTimers()) return reactAsyncWrapper(wait);
    const left = timeLeft();
    if (left < REFUSE_BELOW_MS) {
      return Promise.reject(
        new Error(
          `a wait or user action began with only ${left} ms left before its row's deadline: ` +
            `refused because the ${WAIT_BUDGET_MS} ms budget could outlast its guard`
        )
      );
    }
    return reactAsyncWrapper(wait);
  },
});

// A route a test answers - `answerRoute` above this seam, `answerRequests` at it - is that test's:
// the next test answers its own.
afterEach(resetRouteAnswers);
afterEach(forgetTestAnswers);

class WebSocketStub {
  binaryType = "arraybuffer";
  identifier = 0;
  readyState = 0;

  addEventListener(..._args: unknown[]): void {}

  close(): void {
    this.readyState = 3;
  }

  removeEventListener(..._args: unknown[]): void {}

  send(..._args: unknown[]): void {}
}

globalThis.WebSocket = WebSocketStub as unknown as typeof WebSocket;

// happy-dom loads no style sheet, so a script that reads a colour token's value off the root
// element (`theme/color-tokens.ts`: a collaborator's presence colour, the delivery charts) would
// read "" in every unit test. The tokens such a script reads are those of `styles.css`'s
// `@theme static` block, so each of them is set on the root element's own style, with the light
// scheme's value as that block declares it: read from the style sheet itself, so no test keeps a
// copy of a value. They are set as this file loads, for what a test file's module scope reads,
// and again before each row, since a row may set one of its own or remove one. Only a token
// whose value differs is written: each write rewrites the root element's `style` attribute.
const STATIC_COLOR_TOKENS: readonly (readonly [property: string, value: string])[] =
  themeTokenDeclarations(readFileSync(join(import.meta.dir, "..", "styles.css"), "utf8"))
    .filter(({ block }) => block === "@theme static")
    .map(({ property, value }) => [property, value] as const);
function setStaticColorTokens(): void {
  const style = document.documentElement.style;
  for (const [property, value] of STATIC_COLOR_TOKENS) {
    if (style.getPropertyValue(property) !== value) style.setProperty(property, value);
  }
}
setStaticColorTokens();
beforeEach(setStaticColorTokens);

// A failing assertion prints the values it compared, and happy-dom's DOM nodes print as their
// whole object graph - megabytes for one element, which buries or replaces the failure. Nodes
// print as their own markup instead. Bun asks a value for this only when a single-value matcher
// reports (`toBe`, `toBeNull`, `toBeUndefined`, `toContain`); the diff matchers
// (`toEqual`, `toStrictEqual`, `toMatchObject`, `toHaveBeenCalledWith`) and snapshots walk the
// object themselves and ignore it, so compare a node with `toBe` or map it to a string first.
Object.defineProperty(Node.prototype, Bun.inspect.custom, {
  configurable: true,
  value(this: Node): string {
    // A document has no markup and an empty `textContent`, so the node name is what is left to
    // print for one.
    return this instanceof Element
      ? this.outerHTML
      : `${this.nodeName} ${JSON.stringify(this.textContent)}`;
  },
  writable: true,
});

// TanStack batches observer notifications through a scheduler that happy-dom does not
// drive promptly; flushing synchronously keeps query updates inside React's act() scope
// so assertions after setQueryData do not wait on a stalled timer.
notifyManager.setScheduler((callback) => callback());

// Ask-reply and ask-answer drafts live in module-level stores that outlive every render, so a
// draft one test leaves behind would pre-fill the next test's composer or answer box for the
// same ask id. A refusal of Approve for the form of The Spec is kept in one too
// (`form-refusals.ts`), which would show on the next test's card of that ask id.
// What every draft store kept in the tab's storage goes too, the composers' own with it: their
// stores go with the test's query client, and the next test's sign-in would take it up.
afterEach(resetReplyDrafts);
afterEach(resetAnswerDrafts);
afterEach(resetDraftStorage);
afterEach(resetFormRefusals);

// A write a test leaves out keeps writing what it keeps, and the next test's signed-in app would
// take it up again (`Writes.resume`): each test's are let go, their trying stopped first, since a
// store outlives its test and would go on retrying into the tests and files after it
// (`watchWriteStores`). Without this, one process running every file leaves writes retrying into
// later files - sends to an agent session (`POST /api/v1/agents/<session>/messages`) and asks'
// answers (`POST /api/v1/asks/<id>/answer`), in numbers that vary from run to run - and each is
// a request no handler answers (`network.ts`), which fails whichever test is running then. So is
// the issue state the last pin answered let go, which the next pin would otherwise write over.
const madeStores = new Set<Writes>();
watchWriteStores((store) => madeStores.add(store));
afterEach(() => {
  for (const store of madeStores) store.clear();
  madeStores.clear();
});
afterEach(resetWriteStorage);
afterEach(resetReadHolds);
afterEach(resetPinState);
// Whether Dispatch could be reached is the page's to learn afresh: a request one test failed would
// otherwise make the next test's first answer start every waiting write's backoff over.
afterEach(resetReachability);
// So is whether the page went: a row that tells the page it goes (`pagehide`) ends no page, and
// the next row's writes would else all be sent as the page goes (`api/client.ts`'s `pageGoing`).
afterEach(resetPageGoing);
// So is an opened hit's retry (`features/search/opened-hits.ts`), which outlives the bar on purpose
// and so outlives the row that opened the hit: a retry still waiting would be sent in the next row,
// where nothing answers it.
afterEach(resetOpenedHits);
// The origins a whoami answer named are the page's for every later read (`origins.ts`): a test
// whose fake whoami named a second origin would otherwise have the next test read its links
// against it.
afterEach(() => setDispatchOrigins([]));
// Every `<Timestamp>` shares one tick (`Timestamp.tsx`) that outlives the row that armed it, and a
// tick a row did not start must not land in another row as an update outside act. One armed on a
// fake clock the row put back never fires and would leave the tick marked as armed, so no later
// `<Timestamp>` would tick. `clearTimeout` clears a timer of either clock (measured on Bun 1.4.4),
// so this reset needs no place relative to the clock restore below.
afterEach(resetTimestampTick);
afterEach(resetPeriodsForTests);
// What a page records about itself outlives the test that drew the page, and is that test's
// alone: where the page's own place-keeping last left the window (`readers-place.ts`), which a
// row whose own scroll puts the window there would read as the page's. Each record that a part of
// the page holds only while it is mounted - the reader's scroll and press - is let go by that part
// as it unmounts, and needs nothing here.
afterEach(resetWhereThePageLeftIt);
// A quote no reply box has taken yet (`quote-reply.ts`) is kept by the name of the box's send,
// which a thread's id names. Rows draw their threads under the same ids, so a quote one row handed
// to a box that never mounted would land in the next row's box of that name.
afterEach(resetQuotes);
// Each text a row reads is kept in one module-level cache (`row-references.ts`), and so is the id of
// each list of keys it was read against. A rerun of the file keeps both with the module: a row that
// counts the readings it makes found its texts read by the run before and counted fewer reads than
// it made (19 of 20 reruns of one seed failed). Each row starts with neither. The reset runs before
// each row as well as after it, because a file's own `afterEach` that throws skips every later
// `afterEach` of that row, this preload's included (the hook order below).
beforeEach(resetRowReferenceReadings);
afterEach(resetRowReferenceReadings);

// A fake clock a test installed is put back here as well as in that test's own `finally` or its
// file's `afterEach`, because Bun keeps it across files: a test that installs it and then fails
// before its `try` - an awaited helper of its own, say - would otherwise leave every later test
// in the process, and every later file, with timers that never fire, so one regression reads as
// timeouts everywhere and the real failure is buried. This runs after the resets above it and
// before the checks at the end of this file, which stand last for the reason given there, and
// `useRealTimers` on a test that installed nothing does nothing.
afterEach(() => {
  jest.useRealTimers();
});

// A spy of `quietConsoleError` a row did not restore itself is put back here, as a fake clock is
// just above: one left in place would keep `console.error` quiet for the hooks that run before
// the next row. It runs before the network report and the act check below, either of whose throws
// would otherwise skip it.
afterEach(restoreQuietConsoleError);

// A row in which React printed an act message fails with what React printed (`act-warnings.ts`).
// The hook order this rests on, measured on Bun 1.4.4: after a row, its file's `afterEach` hooks
// run and then this preload's, in the order they were registered, and an `afterEach` that throws
// skips every later `afterEach` of that row. A file's `afterAll` runs before this preload's, and a
// preload `afterAll` that throws is reported as `(fail) (unnamed)` under the file and skips every
// preload `afterAll` after it.
//
// So the `afterEach` below, the preload's last, checks for network requests, act messages and
// real-clock product timers together. As separate hooks, the first to throw would skip the rest.
// Placed earlier, a check that throws would leave the next row what every reset above clears,
// the fake clock and the quiet spy. That hook charges an act message to the
// row that printed it, that row's earlier `afterEach` hooks included. A message printed between
// two rows, or in a row whose check was skipped because one of the file's own `afterEach` hooks
// threw first, is charged to the next row, hence "in or before this row"; the failure's test
// frames still point at the code that printed it. A message printed after the last row's check,
// or in a last row whose check was skipped, fails the file through the `afterAll` below, hence
// "in or after this file's last row".
//
// That `afterAll` runs the same checks, once per file under `--parallel`, which `test:web` passes;
// a plain `bun test` over several files runs it once, at the end of the run. Keep this block the
// last of the file, so its checks run after every other hook of this file and its throws skip
// none of them: a hook added later goes above it. One `afterEach` still runs after the one below:
// the row-deadline preload's mark of the row's end, since that preload is the last of
// `test:web`'s list (the wait budget above says why). A throw here skips that mark, as a
// preload's `afterEach` that throws skips the next preload's (measured on Bun 1.4.4; the mark
// that preload's `beforeEach` registers for the end of the row's body still ran, before the
// file's hooks). After a row these checks failed, a hook that runs before the next row's start
// mark - a `describe`'s `beforeAll` - then counts its waits from an earlier mark (the end of that
// row's body, or its start where the row held the fake clock), so they end earlier than its own
// clock would allow, never later.
//
// The `beforeEach` puts back a spy of `quietConsoleError` that the row before left in place
// because one of that row's own `afterEach` hooks threw before the one beside the clock restore
// ran.
installActMessageRecorder();
beforeEach(restoreQuietConsoleError);

// A request answered by nothing fails its test (`network.ts`), even one a page swallowed in a
// `catch`, through the `afterEach` below; one made after the file's last test - a write loop's
// retry, which no test is left to fail - fails the file, through the `afterAll` beside it.
const reportReachedNetwork = () => {
  const reached = requestsThatReachedNetwork();
  if (reached.length === 0) return;
  throw new Error(`requests reached the network, answered by nothing: ${reached.join(", ")}`);
};

/** Runs all three checks and reports their failures together. */
function runChecks(where: string): void {
  const failures: Error[] = [];
  for (const check of [
    reportReachedNetwork,
    () => failOnActMessages(where),
    () => failOnRealClockProductTimers(where),
  ]) {
    try {
      check();
    } catch (failure) {
      failures.push(failure as Error);
    }
  }
  if (failures.length > 1) throw new Error(failures.map((failure) => failure.message).join("\n"));
  if (failures.length === 1) throw failures[0];
}
afterEach(() => runChecks("in or before this row"));
afterAll(() => runChecks("in or after this file's last row"));
