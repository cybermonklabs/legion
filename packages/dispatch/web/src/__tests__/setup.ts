import { afterAll, afterEach, beforeEach, expect, jest } from "bun:test";
import { themeTokenDeclarations } from "@legion/design/checks/built-css-tokens";
import { resetUnsavedInput } from "@legion/proof-editor/editing-session";
import { deadlineFor } from "@legion/test-fixtures/deadline";
import { timeLeft } from "@legion/test-fixtures/wait";
import { configure, getConfig } from "@testing-library/react";
import "fake-indexeddb/auto";
import { notifyManager } from "@tanstack/react-query";
import { resetPageGoing } from "../api/client";
import { resetDispatchClock } from "../api/dispatch-clock";
import { setDispatchOrigins } from "../api/origins";
import { resetReachability } from "../api/reachability";
import { resetTimestampTick } from "../components/list/age";
import { loadPanelParts } from "../components/panel-parts-store";
import { resetSendTakes } from "../features/agent-view/send-takes";
import { resetTreeLineStores } from "../features/conversation-tree/tree-line-store";
import { resetFormRefusals } from "../features/doc/form-refusals";
import { resetAnswerDrafts } from "../features/inbox/answer-drafts";
import { resetReplyDrafts } from "../features/inbox/reply-drafts";
import { resetPinState } from "../features/issue/pin-write";
import { resetRowReferenceReadings } from "../features/issue-page/row-references";
import { loadTodaysFrame } from "../features/issue-page/todays-frame-load";
import { resetKnownSessions } from "../features/refs/known-sessions";
import { resetOpenedHits } from "../features/search/opened-hits";
import { loadDialogParts } from "../features/shell/dialog-parts-store";
import { resetQuotes } from "../features/threads/quote-reply";
import { resetDraftStorage } from "../features/writes/draft-store";
import { resetWriteStorage } from "../features/writes/write-storage";
import { type Writes, watchWriteStores } from "../features/writes/write-store";
import { resetFirstLoads } from "../lib/first-load";
import { resetReadObservation } from "../lib/read-observation";
import { resetWhereThePageLeftIt } from "../lib/readers-place";
import { readAppStyles } from "../theme/read-app-styles";
import {
  failOnActMessages,
  installActMessageRecorder,
  restoreQuietConsoleError,
} from "./act-warnings";
import { reportableJestDomMatchers } from "./jest-dom-matchers";
import { forgetTestAnswers, requestsThatReachedNetwork } from "./network";
import { resetRouteAnswers } from "./send-answers";

expect.extend(reportableJestDomMatchers());

await loadPanelParts();
await loadDialogParts();
await loadTodaysFrame();

(globalThis as unknown as { jest: typeof jest }).jest = jest;

const FAKE_CLOCK_WAIT_BUDGET_MS = 10_000;
const reactAsyncWrapper = getConfig().asyncWrapper;
configure({
  asyncWrapper: (wait) => {
    if (jest.isFakeTimers()) {
      configure({ asyncUtilTimeout: FAKE_CLOCK_WAIT_BUDGET_MS });
      return reactAsyncWrapper(wait);
    }
    const left = timeLeft();
    if (left === 0) {
      const { source } = deadlineFor(performance.now(), "setup.ts's wait guard");
      return Promise.reject(
        new Error(
          `a wait or user action began with no time left before its deadline, ${source}: ` +
            "refused, so the row ends here, at this line, inside its guard"
        )
      );
    }
    configure({ asyncUtilTimeout: left });
    return reactAsyncWrapper(wait);
  },
});

afterEach(resetRouteAnswers);
afterEach(forgetTestAnswers);
afterEach(() => {
  for (const key of Object.keys(window.localStorage)) {
    if (key.startsWith("dispatch.inbox.view:")) window.localStorage.removeItem(key);
  }
});

const TEST_LOGINS = ["alice", "bob", "carol"];

const TODAYS_CONVERSATION_KEYS = TEST_LOGINS.map((login) => `dispatch.conversation.page:${login}`);

const ISSUE_PAGE_KEYS = TEST_LOGINS.map((login) => `dispatch.issue.page:${login}`);

const todaysIssuePageKeys = new Set<string>();

beforeEach(() => {
  for (const key of TODAYS_CONVERSATION_KEYS) window.localStorage.setItem(key, "today");
  for (const key of ISSUE_PAGE_KEYS) {
    if (window.localStorage.getItem(key) !== null) continue;
    window.localStorage.setItem(key, "tabs");
    todaysIssuePageKeys.add(key);
  }
});
afterEach(() => {
  for (const key of TODAYS_CONVERSATION_KEYS) window.localStorage.removeItem(key);
  for (const key of todaysIssuePageKeys) window.localStorage.removeItem(key);
  todaysIssuePageKeys.clear();
});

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

const STATIC_COLOR_TOKENS: readonly (readonly [property: string, value: string])[] =
  themeTokenDeclarations(readAppStyles())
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

Object.defineProperty(Node.prototype, Bun.inspect.custom, {
  configurable: true,
  value(this: Node): string {
    return this instanceof Element
      ? this.outerHTML
      : `${this.nodeName} ${JSON.stringify(this.textContent)}`;
  },
  writable: true,
});

const INTERACTIVE_CONTENT =
  'a[href], audio[controls], button, details, embed, iframe, img[usemap], input:not([type="hidden"]), label, select, textarea, video[controls]';
const activatingDispatch = HTMLLabelElement.prototype.dispatchEvent;
const plainDispatch: typeof activatingDispatch = Object.getPrototypeOf(
  HTMLLabelElement.prototype
).dispatchEvent;
HTMLLabelElement.prototype.dispatchEvent = function (this: HTMLLabelElement, event: Event) {
  const inner = event.target instanceof Element ? event.target.closest(INTERACTIVE_CONTENT) : null;
  const ownContent = inner !== null && inner !== this && this.contains(inner);
  return (ownContent ? plainDispatch : activatingDispatch).call(this, event);
};

notifyManager.setScheduler((callback) => callback());

afterEach(resetReplyDrafts);
afterEach(resetAnswerDrafts);
afterEach(resetDraftStorage);
afterEach(resetSendTakes);
afterEach(resetFormRefusals);
afterEach(resetTreeLineStores);

const madeStores = new Set<Writes>();
watchWriteStores((store) => madeStores.add(store));
afterEach(() => {
  for (const store of madeStores) store.clear();
  madeStores.clear();
});
afterEach(resetWriteStorage);
afterEach(resetPinState);
afterEach(resetReachability);
afterEach(resetKnownSessions);
afterEach(resetPageGoing);
afterEach(resetDispatchClock);
afterEach(resetUnsavedInput);
afterEach(resetOpenedHits);
afterEach(() => setDispatchOrigins([]));
afterEach(resetTimestampTick);
afterEach(resetWhereThePageLeftIt);
afterEach(resetQuotes);
afterEach(resetFirstLoads);
afterEach(resetReadObservation);
beforeEach(resetRowReferenceReadings);
afterEach(resetRowReferenceReadings);

afterEach(() => {
  jest.useRealTimers();
});

afterEach(restoreQuietConsoleError);

installActMessageRecorder();
beforeEach(restoreQuietConsoleError);

const reportReachedNetwork = () => {
  const reached = requestsThatReachedNetwork();
  if (reached.length === 0) return;
  throw new Error(`requests reached the network, answered by nothing: ${reached.join(", ")}`);
};

function runChecks(where: string): void {
  const failures: Error[] = [];
  for (const check of [reportReachedNetwork, () => failOnActMessages(where)]) {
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
