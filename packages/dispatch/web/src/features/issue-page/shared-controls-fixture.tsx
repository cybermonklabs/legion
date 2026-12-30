import { COLOR_FAMILIES, isRawColorUtility } from "@legion/design/checks";
import { CONTROL_FOCUS_RING } from "@legion/design/ui";
import { turn } from "@legion/test-fixtures/fake-clock";
import { hashKey, type QueryClient, type QueryKey } from "@tanstack/react-query";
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
import { PAGE_PALETTE, rolesSetBy } from "../../theme/page-palette-fixture";
import { focusVisibleRing } from "../../theme/shell-classes";
import { handOnPeople } from "../ask-body/hand-on-people";
import { ProofDocument } from "../doc/ProofDocument";
import { DocumentRuntime } from "../doc/runtime";
import { DefinePopover } from "../inbox/DefinePopover";
import { RewriteBadge } from "../inbox/RewriteBadge";
import { issuePriority } from "../issue/issue-priority";
import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { MarginProvider } from "../margin/margin-context";
import { NoTooltips } from "./NoTooltips";

export type Surface = "inside" | "outside";

const drawnClients = new Map<HTMLElement, QueryClient>();

const heldReads = new Map<string, number>();

function clientsOnThePage(): QueryClient[] {
  for (const container of drawnClients.keys()) {
    if (!container.isConnected) drawnClients.delete(container);
  }
  return [...drawnClients.values()];
}

function readsOut(): string[] {
  return clientsOnThePage().flatMap((client) =>
    client
      .getQueryCache()
      .findAll({ fetchStatus: "fetching" })
      .map((query) => query.queryHash)
      .filter((key) => !heldReads.has(key))
  );
}

export function draw(node: ReactNode, surface: Surface): RenderResult {
  if (clientsOnThePage().length === 0) heldReads.clear();
  const view = renderWithQueries(
    <MemoryRouter>{surface === "inside" ? <NoTooltips>{node}</NoTooltips> : node}</MemoryRouter>
  );
  drawnClients.set(view.container, view.client);
  return view;
}

export function undraw(view: RenderResult): void {
  view.unmount();
  view.container.remove();
}

export function heldRead<T>(queryKey: QueryKey, answer: Promise<T>): Promise<T> {
  const key = hashKey(queryKey);
  heldReads.set(key, (heldReads.get(key) ?? 0) + 1);
  const settle = (): void => {
    const left = (heldReads.get(key) ?? 1) - 1;
    if (left > 0) heldReads.set(key, left);
    else heldReads.delete(key);
  };
  answer.then(settle, settle);
  return answer;
}

export async function settleReads(): Promise<void> {
  await act(turn);
  await onRealTurns(() => readsOut().length === 0, "every read of the drawn trees answered", {
    state: () => `out: ${readsOut().join(", ")}; held: ${[...heldReads.keys()].join(", ")}`,
  });
}

export function tokens(className: string): string[] {
  return className.split(/\s+/).filter(Boolean);
}

export function classOf(element: Element): string[] {
  return tokens(element.getAttribute("class") ?? "");
}

const HOLDS_ITS_LINE = [
  "flex-none",
  "shrink-0",
  "text-nowrap",
  "truncate",
  "whitespace-nowrap",
  "whitespace-pre",
];

export function holdsItsLine(element: Element): string[] {
  const held = classOf(element).filter((token) => HOLDS_ITS_LINE.includes(token));
  return element instanceof HTMLElement && element.style.flexShrink === "0"
    ? [...held, "flex-shrink: 0"]
    : held;
}

const FOCUS_VARIANTS: readonly string[] = [
  "focus",
  "focus-visible",
  "group-focus-visible",
  "has-focus-visible",
];

const KEPT_FOCUS_TOKENS: ReadonlySet<string> = new Set(
  [
    CONTROL_FOCUS_RING,
    focusBorder,
    focusRing,
    focusVisibleRing,
    groupFocusVisibleRing,
    hasFocusVisibleRing,
    ...tokens(pageField).filter((token) => token.startsWith("focus:")),
  ].flatMap(tokens)
);

const FOCUS_INDICATOR = /^(?:border(?:-[xytrblse])?|ring(?:-offset)?|outline)-/;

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

function forcedSystemColour(variants: readonly string[], utility: string): boolean {
  if (!variants.includes("forced-colors")) return false;
  const value = /-\[([A-Za-z]+)\]$/.exec(utility)?.[1];
  return value !== undefined && SYSTEM_COLOURS.has(value.toLowerCase());
}

function splitToken(token: string): {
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

const COLOUR_PROPERTY =
  /^-?(?:text-shadow|text|bg|border(?:-[xytrblse])?|outline|ring(?:-offset)?|inset-ring|shadow|inset-shadow|drop-shadow|fill|stroke|decoration|divide|placeholder|caret|accent|from|via|to)-(.+)$/;
const SHADE = new RegExp(`^(?:${COLOR_FAMILIES.join("|")})-\\d{2,3}$`);

function isDashboardColour(name: string): boolean {
  return Object.hasOwn(THEME_COLORS, name) || THEME_TINTS.some((tint) => tint === name);
}

function colourOf(utility: string): string | undefined {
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

const PALETTE_ROLES: ReadonlySet<string> = new Set(rolesSetBy(PAGE_PALETTE));

export function offPageColours(
  name: string,
  elements: readonly Element[]
): { readonly colours: number; readonly offenders: string[] } {
  const offenders: string[] = [];
  let colours = 0;
  for (const element of elements) {
    const paletted = element.matches(PAGE_PALETTE);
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
      if (paletted && PALETTE_ROLES.has(colour)) continue;
      if (!Object.hasOwn(PAGE_COLORS, colour)) offenders.push(`${where} ${token}: no page colour`);
    }
  }
  return { colours, offenders };
}

export const LIVE_SESSION = "session-live-0001";
export const STALLED_SESSION = "session-stalled-02";
export const GONE_SESSION = "session-gone-00003";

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

export const architecture: ArchitectureTree = {
  components: [
    {
      dependencies: [],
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

export type UncarriedApproval = Omit<ArtifactApproval, "carries_version">;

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

export const CLAIMED_AT = "2026-09-24T06:00:00Z";

export const REWRITE_FAILED_REASON = "The rewrite left out a fact the question needs.";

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

export function HandOnPickerOpen({ ask, assignee }: { ask: Ask; assignee: string }): ReactNode {
  const anchor = useRef<HTMLSpanElement>(null);
  return (
    <>
      <span ref={anchor} />
      <PeoplePicker
        {...handOnPeople(ask, assignee)}
        anchorRef={anchor}
        onOpenChange={() => undefined}
        onPick={() => undefined}
        open
      />
    </>
  );
}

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
