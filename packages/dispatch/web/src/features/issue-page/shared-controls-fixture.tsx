import { turn } from "@legion/test-fixtures/fake-clock";
import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { act, type RenderResult } from "@testing-library/react";
import { type ReactNode, useRef } from "react";
import { MemoryRouter } from "react-router-dom";

import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { onRealTurns } from "../../__tests__/fake-clock";
import { artifact as specDocument } from "../../__tests__/proof-document";
import { renderWithQueries } from "../../__tests__/query-provider";
import type {
  Agent,
  ArchitectureTree,
  Artifact,
  ArtifactApproval,
  Ask,
  AskRead,
  Definition,
  Priorities,
  PriorityRow,
} from "../../api/types";
import { PeoplePicker } from "../../components/PeoplePicker";
import {
  focusBorder,
  focusRing,
  groupFocusVisibleRing,
  hasFocusVisibleRing,
  PAGE_COLORS,
  pageField,
  THEME_COLORS,
  THEME_TINTS,
} from "../../theme/classes";
import { COLOR_FAMILIES, isRawColorUtility } from "../../theme/raw-color-pattern";
import { focusVisibleRing } from "../../theme/shell-classes";
import { ProofDocument } from "../doc/ProofDocument";
import { DocumentRuntime } from "../doc/runtime";
import { DefinePopover } from "../inbox/DefinePopover";
import { RewriteBadge } from "../inbox/RewriteBadge";
import { issuePriority } from "../issue/issue-priority";
import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { MarginProvider } from "../margin/margin-context";
import { NoTooltips } from "./NoTooltips";

/** What `shared-controls.options.test.tsx` and `shared-controls.tooltips.test.tsx` both draw the
 *  shared controls with, and read them by. */

/** Which side of `NoTooltips` a control is drawn on: `inside` is the new issue page's surface,
 *  `outside` every page of `main`. */
export type Surface = "inside" | "outside";

/** The query client of each tree `draw` drew, by the container it is drawn in. */
const drawnClients = new Map<HTMLElement, QueryClient>();

/** One entry for each call of a read that a case holds on purpose (`heldRead`), kept until the
 *  answer it was given settles. */
const heldReads = new Set<object>();

/** The query clients of the drawn trees still on the page. A tree whose container has left it
 *  (`undraw`, or the cleanup after each test) is forgotten. */
function clientsOnThePage(): QueryClient[] {
  for (const container of drawnClients.keys()) {
    if (!container.isConnected) drawnClients.delete(container);
  }
  return [...drawnClients.values()];
}

/** The reads still out in the drawn trees on the page, each by its query key. */
function readsOut(): string[] {
  return clientsOnThePage().flatMap((client) =>
    client
      .getQueryCache()
      .findAll({ fetchStatus: "fetching" })
      .map((query) => JSON.stringify(query.queryKey))
  );
}

/** Draws `node` the way a page does: under a router and a query client of its own, inside
 *  `NoTooltips` or outside it. A draw onto a page that holds no earlier draw starts with no read
 *  held, so a read an earlier case held and never answered is not counted for this one. */
export function draw(node: ReactNode, surface: Surface): RenderResult {
  if (clientsOnThePage().length === 0) heldReads.clear();
  let client: QueryClient | undefined;
  function ClientOfTheDraw({ children }: { children: ReactNode }): ReactNode {
    client = useQueryClient();
    return children;
  }
  const view = renderWithQueries(
    <MemoryRouter>{surface === "inside" ? <NoTooltips>{node}</NoTooltips> : node}</MemoryRouter>,
    { wrapper: ClientOfTheDraw }
  );
  if (client === undefined) throw new Error("the drawn tree rendered no query client");
  drawnClients.set(view.container, client);
  return view;
}

/** Takes a drawn control off the page, its container with it, so the next draw's read of
 *  `document.body` holds that draw alone. */
export function undraw(view: RenderResult): void {
  view.unmount();
  view.container.remove();
  drawnClients.delete(view.container);
}

/** Marks `answer`, which a stubbed read answers one call with, as a read the case holds on
 *  purpose: `settleReads` waits for every read but it until `answer` settles. A stub that holds
 *  each of its calls marks the answer of each (`read.mockImplementation(() => heldRead(held))`). */
export function heldRead<T>(answer: Promise<T>): Promise<T> {
  const hold = {};
  heldReads.add(hold);
  const settle = (): void => {
    heldReads.delete(hold);
  };
  answer.then(settle, settle);
  return answer;
}

/**
 * Waits until every read the drawn trees started has answered, but those the case holds on
 * purpose (`heldRead`), and every render after an answer has landed. It counts no turns, since
 * how many turns a read's answer takes is the runner's (a loaded one's, or a held answer's): what
 * it waits for is that no query of a drawn tree is fetching beyond the reads held. It first lets
 * the real event loop turn once, inside `act`, so every promise the case's last step chained - a
 * write it answered, a press's handler - has run and started the reads it starts; then it turns
 * the loop inside `act` until the fact holds (`onRealTurns`), so each answer's render lands inside
 * `act` before the fact is read again.
 */
export async function settleReads(): Promise<void> {
  await act(turn);
  await onRealTurns(
    () => readsOut().length <= heldReads.size,
    "every read of the drawn trees answered",
    { state: () => `out: ${readsOut().join(", ") || "none"}; held on purpose: ${heldReads.size}` }
  );
}

/** The tokens of a class string, for reading whether an element carries each. */
export function tokens(className: string): string[] {
  return className.split(/\s+/).filter(Boolean);
}

export function classOf(element: Element): string[] {
  return tokens(element.getAttribute("class") ?? "");
}

/** What holds an element at its width or on one line: `shrink-0` and `flex-none` keep its width
 *  in a flex row, `whitespace-nowrap`, `text-nowrap` and `whitespace-pre` keep its words on one
 *  line, and `truncate` cuts what does not fit. */
export const HOLDS_ITS_LINE = [
  "flex-none",
  "shrink-0",
  "text-nowrap",
  "truncate",
  "whitespace-nowrap",
  "whitespace-pre",
];

/** What of `HOLDS_ITS_LINE` an element carries, its inline `flex-shrink: 0` among them. */
export function holdsItsLine(element: Element): string[] {
  const held = classOf(element).filter((token) => HOLDS_ITS_LINE.includes(token));
  return element instanceof HTMLElement && element.style.flexShrink === "0"
    ? [...held, "flex-shrink: 0"]
    : held;
}

/** The variants under which a utility draws a focus indicator. */
export const FOCUS_VARIANTS: readonly string[] = [
  "focus",
  "focus-visible",
  "group-focus-visible",
  "has-focus-visible",
];

/** The focus indicators kept inside `NoTooltips`, token by token: `main`'s focus indicator - a
 *  focus rule, a ring or an outline drawn under a focus variant - and the page's field rule
 *  (`pageField`, the ink while the field holds the caret). Any other colour of a focus indicator
 *  there is an offender. */
const KEPT_FOCUS_TOKENS: ReadonlySet<string> = new Set(
  [
    focusBorder,
    focusRing,
    focusVisibleRing,
    groupFocusVisibleRing,
    hasFocusVisibleRing,
    ...tokens(pageField).filter((token) => token.startsWith("focus:")),
  ].flatMap(tokens)
);

/** The utilities that draw a focus indicator under a focus variant: a border, a ring or an
 *  outline. What else a focus variant draws - the page's mark behind a menu row the keyboard is on
 *  - is a colour of the page like any other. */
const FOCUS_INDICATOR = /^(?:border(?:-[xytrblse])?|ring(?:-offset)?|outline)-/;

/** The CSS system colours (CSS Color 4). Under forced colours the system draws every colour, so
 *  a `forced-colors:` utility whose value is one of these is no colour off the page's palette;
 *  a `forced-colors:` utility with any other value is judged as any other utility is. */
const SYSTEM_COLOURS: ReadonlySet<string> = new Set(
  [
    "AccentColor",
    "AccentColorText",
    "ActiveText",
    "ButtonBorder",
    "ButtonFace",
    "ButtonText",
    "Canvas",
    "CanvasText",
    "Field",
    "FieldText",
    "GrayText",
    "Highlight",
    "HighlightText",
    "LinkText",
    "Mark",
    "MarkText",
    "SelectedItem",
    "SelectedItemText",
    "VisitedText",
  ].map((name) => name.toLowerCase())
);

/** Whether a token's `variants` and `utility` make a `forced-colors:` utility whose bracketed
 *  value is a CSS system colour, as the pressed chip's outline is (`forcedColorsPressedOutline`). */
function forcedSystemColour(variants: readonly string[], utility: string): boolean {
  if (!variants.includes("forced-colors")) return false;
  const value = /-\[([A-Za-z]+)\]$/.exec(utility)?.[1];
  return value !== undefined && SYSTEM_COLOURS.has(value.toLowerCase());
}

/** A token as its variants and the utility after them. A colon inside brackets or parentheses
 *  is an arbitrary value's (`[overflow-wrap:anywhere]`, `content-[attr(data-initial)]`), not a
 *  variant's. */
export function splitToken(token: string): {
  readonly utility: string;
  readonly variants: string[];
} {
  const variants: string[] = [];
  let depth = 0;
  let start = 0;
  for (let index = 0; index < token.length; index += 1) {
    const character = token[index];
    if (character === "[" || character === "(") depth += 1;
    else if (character === "]" || character === ")") depth -= 1;
    else if (character === ":" && depth === 0) {
      variants.push(token.slice(start, index));
      start = index + 1;
    }
  }
  return { utility: token.slice(start), variants };
}

/** Every utility that takes a colour after its property, and what follows the property. */
const COLOUR_PROPERTY =
  /^-?(?:text-shadow|text|bg|border(?:-[xytrblse])?|outline|ring(?:-offset)?|inset-ring|shadow|inset-shadow|drop-shadow|fill|stroke|decoration|divide|placeholder|caret|accent|from|via|to)-(.+)$/;
const SHADE = new RegExp(`^(?:${COLOR_FAMILIES.join("|")})-\\d{2,3}$`);

/** Whether `name` is a token of the dashboard's palette (a `THEME_COLORS` role or a
 *  `THEME_TINTS` tint). */
export function isDashboardColour(name: string): boolean {
  return Object.hasOwn(THEME_COLORS, name) || THEME_TINTS.some((tint) => tint === name);
}

/**
 * The colour a utility names, or `undefined` for a utility that names none.
 *
 * The same property prefix carries colours and sizes alike (`text-page-ink` and `text-xs`,
 * `border-page-line` and `border-2`, `ring-page-ink` and `ring-2`), so a utility names a colour
 * by what follows its property, an opacity (`/40`) dropped: a shade of a palette family
 * (`sky-700`), one of the keyword colours `white`, `black` and `transparent`, an arbitrary colour
 * (`[#fff]`, `[rgb(…)]`, `[color:…]`, `[var(--color-…)]`), a token of the dashboard's palette by
 * its own name (a `THEME_COLORS` role such as `ink-muted`, `surface` or `danger`, or a
 * `THEME_TINTS` tint such as `details-scrim`), which `PAGE_COLORS` never holds, so the issue page
 * drawing one fails, or a token of the page's palette by its own name (`page-ink`, `icon-rail`),
 * which `PAGE_COLORS` must then hold, so a misspelt page token is a colour and fails. Anything
 * else after the same prefixes names no colour: a size (`text-xs`, `border-2`, `ring-2`,
 * `border-l-4`), a style (`border-dashed`, `outline-none`, `text-left`, `shadow-lg`), an
 * arbitrary value that is no colour (`text-[10px]`), and `current` and `inherit`, which paint the
 * element's own text colour rather than name one; that text colour is a token of its own, read
 * here too.
 */
export function colourOf(utility: string): string | undefined {
  const named = COLOUR_PROPERTY.exec(utility)?.[1];
  if (named === undefined) return undefined;
  const name = named.replace(/\/(?:\d+|\[[^\]]*\])$/, "");
  if (SHADE.test(name) || name === "white" || name === "black" || name === "transparent") {
    return name;
  }
  if (/^\[(?:#|rgba?\(|hsla?\(|oklch\(|oklab\(|color:|var\(--color-)/.test(name)) return name;
  if (isDashboardColour(name)) return name;
  return /^(?:page|icon-rail)(?:-[a-z]+)*$/.test(name) ? name : undefined;
}

/** What `elements` draw that is no colour of the page: each token the palette guard reads as
 *  raw, each colour `PAGE_COLORS` does not name, and each colour of a focus indicator that is
 *  neither `main`'s nor the page's field's (`KEPT_FOCUS_TOKENS`), which is kept whole; a system
 *  colour under forced colours (`forcedSystemColour`) is skipped. Each offender names the element
 *  it is on after `name`, what the elements are of. */
export function offPageColours(
  name: string,
  elements: readonly Element[]
): { readonly colours: number; readonly offenders: string[] } {
  const offenders: string[] = [];
  let colours = 0;
  for (const element of elements) {
    const testId = element.getAttribute("data-testid");
    const where = `${name}: <${element.tagName.toLowerCase()}${testId === null ? "" : ` data-testid="${testId}"`}>`;
    for (const token of classOf(element)) {
      const { utility, variants } = splitToken(token);
      const focused = variants.some((variant) => FOCUS_VARIANTS.includes(variant));
      if (focused && KEPT_FOCUS_TOKENS.has(token)) continue;
      if (focused && FOCUS_INDICATOR.test(utility) && colourOf(utility) !== undefined) {
        offenders.push(
          `${where} ${token}: a focus indicator that is neither main's nor the page's`
        );
        continue;
      }
      if (forcedSystemColour(variants, utility)) continue;
      if (isRawColorUtility(utility)) {
        offenders.push(`${where} ${token}: a raw colour`);
        continue;
      }
      const colour = colourOf(utility);
      if (colour === undefined) continue;
      colours += 1;
      if (!Object.hasOwn(PAGE_COLORS, colour)) offenders.push(`${where} ${token}: no page colour`);
    }
  }
  return { colours, offenders };
}

export const LIVE_SESSION = "session-live-0001";
export const STALLED_SESSION = "session-stalled-02";
export const GONE_SESSION = "session-gone-00003";

/** One session as `GET /api/v1/agents` lists it, seen three minutes ago (`AgentName.test.tsx`'s
 *  `listed`, which takes the heartbeat where this one takes the state). */
export function listed(sessionId: string, title: string, state: Agent["state"] = "live"): Agent {
  return {
    capabilities: [],
    dir: "/w",
    host: "host",
    last_activity: null,
    last_seen: Date.now() - 3 * 60_000,
    machine_id: "host",
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    state,
    title,
  };
}

/** A priority as the priorities read answers it (`IssuePriorityLine.test.tsx`'s `priority`). */
function priority(id: string, title: string): PriorityRow {
  return {
    description: "",
    id,
    made_at: "2026-11-01T00:00:00Z",
    made_by: { id: "alice", kind: "user" },
    owner: "ACME controller",
    rank: id,
    state: "live",
    title,
    work: {
      by_status: {},
      claimed: 0,
      closed_last_7_days: 0,
      newest_event_at: null,
      open_asks: 0,
    },
  };
}

export const priorities: Priorities = {
  priorities: [
    priority("evals-now", "Evals collecting data now"),
    priority("rocq-lean", "Rocq and Lean speed work restarted"),
  ],
  priority_work_parked: { by_priority: {}, count: 0, issues: [] },
  work_under_no_priority: { by_project: {}, count: 0, issues: [] },
};

/** The project's architecture, holding the one component the components line names (the first
 *  of `IssueComponentsLine.test.tsx`'s `tree`). */
export const architecture: ArchitectureTree = {
  components: [
    {
      depends_on: [],
      done: 0,
      external: false,
      id: "dispatch-server",
      issues: [],
      own_done: 0,
      own_total: 0,
      parent: null,
      paths: [],
      prose: "",
      source: "legion/legion",
      title: "Dispatch server",
      total: 0,
    },
  ],
  not_architectural: [],
  retired_links: [],
  sources: [],
  totals: {
    components_without_work: 0,
    issues_done: 0,
    issues_total: 0,
    not_architectural: 0,
    retired_links: 0,
    unassigned: 0,
  },
  unassigned: [],
};

export const SPEC_ID = "artifact-spec";
export const VERIFICATION_ID = "artifact-verification";

/** An approval as a case writes it for `doc`, which gives it `carries_version` null: the latest
 *  review of no document these cases draw is a carry. */
export type UncarriedApproval = Omit<ArtifactApproval, "carries_version">;

/** A document of the issue (`ApprovalSteps.test.tsx`'s `doc`). */
export function doc(id: string, name: string, approval?: UncarriedApproval): Artifact {
  return {
    created_at: "2026-09-09T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id,
    issue_key: "CORE-1",
    kind: "doc",
    name,
    primary: id === SPEC_ID,
    project: "CORE",
    ref_key: `CORE-1/${name}`,
    session_id: null,
    slug: name.replace(".", "-"),
    versions: [],
    ...(approval === undefined ? {} : { approval: { ...approval, carries_version: null } }),
  };
}

/** An open blocking question the live session asked, as the Inbox hands it (`AskCard.test.tsx`'s
 *  `answeredAsk`, still open). */
export function openAsk(overrides: Partial<Ask> = {}): Ask {
  return {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: {
      id: LIVE_SESSION,
      kind: "session",
      origin: { session_title: "Implementer", tmux: "legion:3" },
    },
    block_id: null,
    created_at: "2026-10-08T00:00:00Z",
    edited_at: null,
    id: "ask-1",
    issue_key: "CORE-1",
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: [{ label: "Ship" }, { label: "Hold" }],
    question: "Which release path?",
    state: "open",
    urgency: "blocking",
    waiting_on: "human",
    ...overrides,
  };
}

/** The open request for the spec's version 1, which an approval entry's version link reads. */
export const specRequest: Ask = openAsk({
  approval: {
    artifact_id: SPEC_ID,
    documents: null,
    name: "spec.md",
    requested_version: 1,
    version: 1,
  },
  id: "ask-spec",
  kind: "approval",
});

/** The ask's read, as `GET /api/v1/asks/{id}` answers it before anyone answers
 *  (`AskCard.test.tsx`'s `thread`). */
export function threadOf(ask: Ask): AskRead {
  return {
    answers: [],
    ask,
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  };
}

/** The ProofDocument suites' page (`__tests__/proof-document.tsx`'s `renderProofDocument`): the
 *  issue's spec with a fake document runtime and the margin, on its own page. */
export function proofDocument(): ReactNode {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  return (
    <DocumentRuntime.Provider value={fake.runtime}>
      <MarginProvider>
        <ProofDocument
          artifact={specDocument}
          highlight={undefined}
          isClosed={false}
          onToolbarChange={() => undefined}
          onVersionChange={() => undefined}
          owner={{ key: "CORE-1", kind: "issue" }}
          showDiff={false}
          surface="page"
          user={{ event_head: "0", kind: "user", login: "alice" }}
          version={undefined}
        />
      </MarginProvider>
    </DocumentRuntime.Provider>
  );
}

/** The header's priority write, which no case presses. It draws no priority; a case that draws
 *  one spreads it with its own `shown`. */
export const idlePriorityWrite: IssuePriorityWrite = {
  failed: false,
  pending: false,
  retry: () => undefined,
  shown: issuePriority({ priority: null }),
  stopped: undefined,
  submit: () => undefined,
};

export const minutesFromNow = (minutes: number) =>
  new Date(Date.now() + minutes * 60_000).toISOString();

/** The instant the claims of a case were made at. */
export const CLAIMED_AT = "2026-09-24T06:00:00Z";

/** Why the failed rewrite `rewriteBadges` draws was not applied, as Dispatch says it. */
export const REWRITE_FAILED_REASON = "The rewrite left out a fact the question needs.";

/** The ask card's rewrite badge (`RewriteBadge`) in each state it draws, as the card draws it
 *  with its key `w`: a rewrite running, one in place, the original wording shown in its place,
 *  and one Dispatch did not apply, which a press tries again. */
export function rewriteBadges(): ReactNode {
  const none = () => undefined;
  return (
    <>
      <RewriteBadge onToggle={none} rewrite={{ state: "rewriting" }} showingOriginal={false} />
      <RewriteBadge
        onToggle={none}
        rewrite={{ state: "rewritten" }}
        showingOriginal={false}
        toggleKey="w"
      />
      <RewriteBadge
        onToggle={none}
        rewrite={{ state: "rewritten" }}
        showingOriginal
        toggleKey="w"
      />
      <RewriteBadge
        onRetry={none}
        onToggle={none}
        rewrite={{ reason: REWRITE_FAILED_REASON, state: "failed" }}
        showingOriginal={false}
      />
    </>
  );
}

/** The ask card's hand-on picker (`components/PeoplePicker.tsx`), open under an anchor of its own as the card
 *  opens it under its split button: the people `GET /api/v1/users` lists, the issue's assignee
 *  first, and the person the question waits on now ticked. */
export function HandOnPickerOpen({
  assignee,
  waitingOn,
}: {
  assignee: string;
  waitingOn: string;
}): ReactNode {
  const anchor = useRef<HTMLSpanElement>(null);
  return (
    <>
      <span ref={anchor} />
      <PeoplePicker
        anchorRef={anchor}
        assignee={assignee}
        label="Hand this question to"
        onClose={() => undefined}
        onPick={() => undefined}
        waitingOn={waitingOn}
      />
    </>
  );
}

/** A definition of `words` in the open ask, as `POST /api/v1/definitions` answers it: the
 *  record's meaning with no link, and no side question to the asking session. */
export function definitionOf(words: string, overrides: Partial<Definition> = {}): Definition {
  return {
    agent: { state: "none" },
    artifact_id: null,
    ask_id: "ask-1",
    calls: null,
    created_at: "2026-10-08T00:00:00Z",
    definitions: [{ links: null, meaning: `What ${words} means here.`, words }],
    id: `definition-${words}`,
    inputs: null,
    person: "alice",
    version: null,
    words: [words],
    ...overrides,
  };
}

/** The ask card's Define (`DefinePopover`) of `words` in the open ask, open beside them. */
export function definePopover(words: string): ReactNode {
  return (
    <DefinePopover
      column={{ left: 0, right: 800 }}
      onClose={() => undefined}
      place={{ ask_id: "ask-1" }}
      range={document.createRange()}
      rect={new DOMRect(16, 16, 80, 20)}
      retryKey="d"
      words={words}
    />
  );
}
