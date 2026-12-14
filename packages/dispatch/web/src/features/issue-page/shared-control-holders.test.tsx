import { beforeAll, expect, spyOn, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { graphNode } from "../../__tests__/graph-fixture";
import { panelOf, pickNamed } from "../../__tests__/list-picks";
import { answerRequests } from "../../__tests__/network";
import { documentSurfaceHandlers, artifact as specDocument } from "../../__tests__/proof-document";
import { answerStatesRequests } from "../../__tests__/registry-states";
import { answerAskAnswers } from "../../__tests__/send-answers";
import {
  type ExportedConstant,
  type HolderEntry,
  type OnPageColour,
  type PageTokenColour,
  SHARED_CONTROL_HOLDERS,
  shotSectionOf,
  titlesIn,
} from "../../__tests__/shared-control-holders";
import { ApiError } from "../../api/client";
import {
  artifactBlocksQuery,
  issueAsksQuery,
  prioritiesQuery,
  projectArchitectureSourcesQuery,
  projectsQuery,
  usersQuery,
  whoAmIQuery,
} from "../../api/queries";
import type { ArchitectureSource, Ask, IssueComponents, IssueDetails } from "../../api/types";
import { CopyButton } from "../../components/CopyButton";
import { MultiSelect } from "../../components/MultiSelect";
import { LabelPill, Pill, StatusPill } from "../../components/Pill";
import { PinButton } from "../../components/PinButton";
import * as refusableButtonModule from "../../components/RefusableButton";
import { RefusableButton } from "../../components/RefusableButton";
import * as themeClasses from "../../theme/classes";
import { PAGE_COLORS } from "../../theme/classes";
import * as shellClasses from "../../theme/shell-classes";
import { AskHandOn } from "../ask-body/AskHandOn";
import { ApprovalChip } from "../doc/ApprovalChip";
import { ConnectionDot } from "../doc/ConnectionDot";
import { AskCard } from "../inbox/AskCard";
import { UnsentReply } from "../inbox/AskThread";
import { ApprovalSteps } from "../issue/ApprovalSteps";
import { AssigneeControl } from "../issue/AssigneeControl";
import { ClaimChip } from "../issue/ClaimChip";
import { GitHubLink } from "../issue/GitHubLink";
import { IssueComponentsLine } from "../issue/IssueComponentsLine";
import { IssueLabels } from "../issue/IssueLabels";
import { issuePriority } from "../issue/issue-priority";
import { PriorityControl, PriorityEditor } from "../issue/PriorityControl";
import { RepoControl } from "../issue/RepoControl";
import {
  RouteReachUnknownMarker,
  UnreachableRouteMarker,
  UnresponsiveRouteMarker,
} from "../issue/RouteReach";
import { IssuePriorityLine } from "../priorities/IssuePriorityLine";
import { AgentName, AgentUnresponsiveNote } from "../refs/AgentName";
import { agentsQuery } from "../refs/agent-registry";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { NoTooltips } from "./NoTooltips";
import { CONTROL_LABELS } from "./page-words";
import {
  architecture,
  caseOf,
  classOf,
  doc,
  GONE_SESSION,
  idlePriorityWrite,
  LIVE_SESSION,
  listed,
  openAsk,
  priorities,
  proofDocument,
  SPEC_ID,
  STALLED_SESSION,
  type Surface,
  sessionClaim,
  settleReads,
  specEntry,
  threadOf,
  tokens,
  undraw,
} from "./shared-controls-fixture";

const dispatchRoot = join(import.meta.dir, "..", "..", "..", "..");
const featuresRoot = join(dispatchRoot, "web", "src", "features");
const keysFilePath = join(dispatchRoot, "web", "src", "__tests__", "shared-control-keys.txt");

type ColourEntry = Extract<HolderEntry, { readonly kind: "colour" }>;

const STATIC_MODULES: Readonly<Record<string, Record<string, unknown>>> = {
  "web/src/components/RefusableButton.tsx": refusableButtonModule,
  "web/src/theme/classes.ts": themeClasses,
  "web/src/theme/shell-classes.ts": shellClasses,
};
const moduleCache = new Map<string, Record<string, unknown>>(Object.entries(STATIC_MODULES));

/** The module at `relPath`, a path relative to `packages/dispatch`, imported once; undefined
 *  where no file is there. */
async function loadModule(relPath: string): Promise<Record<string, unknown> | undefined> {
  const cached = moduleCache.get(relPath);
  if (cached !== undefined) return cached;
  const fullPath = join(dispatchRoot, relPath);
  let loaded: Record<string, unknown>;
  try {
    // Runtime-selected module path from a classification entry in shared-control-holders.ts.
    loaded = (await import(fullPath)) as Record<string, unknown>;
  } catch (error) {
    if (!existsSync(fullPath)) return undefined;
    throw error;
  }
  moduleCache.set(relPath, loaded);
  return loaded;
}

async function resolveExportedConstant(
  ref: ExportedConstant
): Promise<
  { readonly ok: true; readonly value: string } | { readonly ok: false; readonly reason: string }
> {
  const mod = await loadModule(ref.module);
  if (mod === undefined) {
    return { ok: false, reason: `module "${ref.module}" does not exist` };
  }
  if (!Object.hasOwn(mod, ref.constant)) {
    return { ok: false, reason: `constant "${ref.constant}" is not exported by "${ref.module}"` };
  }
  const exported = mod[ref.constant];
  const raw =
    ref.property === undefined
      ? exported
      : typeof exported === "object" && exported !== null && Object.hasOwn(exported, ref.property)
        ? (exported as Record<string, unknown>)[ref.property]
        : undefined;
  if (typeof raw !== "string" || raw.trim() === "") {
    const label = ref.property === undefined ? ref.constant : `${ref.constant}.${ref.property}`;
    return {
      ok: false,
      reason: `export "${label}" in "${ref.module}" is not a non-empty class string`,
    };
  }
  return { ok: true, value: raw };
}

function isPageTokenColour(colour: OnPageColour): colour is PageTokenColour {
  return "pageColor" in colour;
}

async function resolveOnPageColour(
  colour: OnPageColour
): Promise<
  { readonly ok: true; readonly value: string } | { readonly ok: false; readonly reason: string }
> {
  if (isPageTokenColour(colour)) {
    if (!Object.hasOwn(PAGE_COLORS, colour.pageColor)) {
      return { ok: false, reason: `pageColor "${colour.pageColor}" is not in PAGE_COLORS` };
    }
    return { ok: true, value: `${colour.prefix}${colour.pageColor}` };
  }
  return resolveExportedConstant(colour);
}

function isColourList(
  value: OnPageColour | readonly OnPageColour[]
): value is readonly OnPageColour[] {
  return Array.isArray(value);
}

function asArray(
  value: OnPageColour | readonly OnPageColour[] | undefined
): readonly OnPageColour[] {
  if (value === undefined) return [];
  return isColourList(value) ? value : [value];
}

interface VisualInventorySnapshot {
  readonly expected: readonly {
    readonly id: string;
    readonly kind: "layout" | "section";
    readonly path: readonly string[];
    readonly route: string;
  }[];
  readonly sections: Readonly<Record<string, readonly string[]>>;
}

/** Reads `shotSections` and `expectedShotsOf` from `e2e/visual-sections.ts` in a plain Bun
 *  process outside happy-dom (`e2e/review-routes.ts` imports `@playwright/test`, whose module
 *  init fires an XMLHttpRequest when happy-dom globals are installed). */
function readVisualInventory(): VisualInventorySnapshot {
  const script = [
    'import { expectedShotsOf, fullPageLayouts, shotSections } from "./e2e/visual-sections.ts";',
    "const sections = Object.fromEntries(Object.entries(shotSections).map(([r, list]) => [r, list.map((s) => s.id)]));",
    "const expected = expectedShotsOf(shotSections, fullPageLayouts).map(({ id, kind, path, route }) => ({ id, kind, path, route }));",
    "process.stdout.write(JSON.stringify({ expected, sections }));",
  ].join(" ");
  const run = Bun.spawnSync([process.execPath, "-e", script], {
    cwd: dispatchRoot,
    stderr: "pipe",
    stdout: "pipe",
  });
  if (run.exitCode !== 0) {
    throw new Error(`failed to read e2e/visual-sections.ts: ${run.stderr.toString("utf8")}`);
  }
  return JSON.parse(run.stdout.toString("utf8")) as VisualInventorySnapshot;
}

// ---------------------------------------------------------------------------------------------
// H1: every captured key is classified and every named holder exists
// ---------------------------------------------------------------------------------------------

test("classifies every key of the deleted table and names a holder that exists", async () => {
  const rawKeys = readFileSync(keysFilePath, "utf8")
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter(Boolean);
  expect(rawKeys.length).toBeGreaterThan(0);

  const keySet = new Set(rawKeys);
  const problems: string[] = [];

  for (const key of rawKeys) {
    if (!Object.hasOwn(SHARED_CONTROL_HOLDERS, key)) {
      problems.push(`missing classification entry for captured key "${key}"`);
    }
  }

  for (const key of Object.keys(SHARED_CONTROL_HOLDERS)) {
    if (!keySet.has(key)) {
      problems.push(
        `classification entry "${key}" does not match any key in shared-control-keys.txt`
      );
    }
  }

  const visualInventory = readVisualInventory();
  const expectedShots = visualInventory.expected;

  for (const [key, entry] of Object.entries(SHARED_CONTROL_HOLDERS)) {
    if (entry.kind === "shot") {
      const parsed = shotSectionOf(entry);
      if (parsed === undefined) {
        problems.push(`shot "${key}": section "${entry.section}" must be "<route>/<id>"`);
        continue;
      }
      const { route, id } = parsed;
      const sectionIds = visualInventory.sections[route];
      if (sectionIds === undefined || !sectionIds.includes(id)) {
        problems.push(`shot "${key}": "${entry.section}" is not in shotSections`);
        continue;
      }
      const matchingShots = expectedShots.filter(
        (shot) => shot.kind === "section" && shot.route === route && shot.id === id
      );
      if (matchingShots.length === 0) {
        problems.push(`shot "${key}": "${entry.section}" yields 0 expected baselines`);
        continue;
      }
      for (const shot of matchingShots) {
        const baselinePath = join(featuresRoot, ...shot.path);
        if (!existsSync(baselinePath)) {
          problems.push(
            `shot "${key}" (${entry.section}): missing baseline web/src/features/${shot.path.join("/")}`
          );
        }
      }
    } else if (entry.kind === "role" || entry.kind === "geometry") {
      const titles = titlesIn(entry.file);
      if (titles === undefined) {
        problems.push(`${entry.kind} "${key}": file "${entry.file}" does not exist`);
      } else if (!titles.has(entry.title)) {
        problems.push(`${entry.kind} "${key}": test "${entry.title}" not found in "${entry.file}"`);
      }
    } else if (entry.kind === "colour") {
      const primary = await resolveExportedConstant(entry);
      if (!primary.ok) {
        problems.push(`colour "${key}": ${primary.reason}`);
      }
      for (const extra of entry.also ?? []) {
        const resolved = await resolveExportedConstant(extra);
        if (!resolved.ok) {
          problems.push(`colour "${key}" (also): ${resolved.reason}`);
        }
      }
      for (const pageColour of asArray(entry.onPage)) {
        const resolved = await resolveOnPageColour(pageColour);
        if (!resolved.ok) {
          problems.push(`colour "${key}" (onPage): ${resolved.reason}`);
        }
      }
    }
  }

  if (problems.length > 0) {
    throw new Error(
      `shared-control classification check failed (${problems.length} problems):\n${problems.map((p) => `  - ${p}`).join("\n")}`
    );
  }
});

// ---------------------------------------------------------------------------------------------
// H2: every `colour` entry draws its named constant (on each side of NoTooltips where two exist)
// ---------------------------------------------------------------------------------------------

const source: ArchitectureSource = {
  branch: "main",
  components: 1,
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  enabled: true,
  last_commit: "3be61df5be90",
  last_error: null,
  last_sync_at: "2026-09-17T00:00:00Z",
  project: "CORE",
  repo: "legion/legion",
};

const GITHUB_ISSUE_URL = "https://github.com/owner/repository/issues/7";
const GITHUB_PR_URL = "https://github.com/owner/repository/pull/8";

const LISTENER = [
  listed(LIVE_SESSION, "Implementer"),
  listed(STALLED_SESSION, "Reviewer", "unresponsive"),
];

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** Builds a QueryClient pre-seeded with every shared control's read query under its own key so
 *  normal read states need no network request or `spyOn(api, ...)`. The agents' states are the
 *  exception: a page reads them in chunks keyed by every name it draws, which
 *  `answerStatesRequests` answers through MSW. Pass `configure` to clear or override specific
 *  keys (e.g. for loading or error states answered through MSW). */
function createSeededClient(configure?: (client: QueryClient) => void): QueryClient {
  const client = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  client.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  client.setQueryData(agentsQuery().queryKey, LISTENER);
  client.setQueryData(prioritiesQuery().queryKey, priorities);
  client.setQueryData(["architecture", "CORE"], architecture);
  client.setQueryData(projectArchitectureSourcesQuery("CORE").queryKey, [source]);
  client.setQueryData(projectsQuery().queryKey, []);
  client.setQueryData(usersQuery().queryKey, [
    { login: "alice@example.com" },
    { login: "bob@example.com" },
  ]);
  client.setQueryData(["github-link", GITHUB_ISSUE_URL], {
    state: "open",
    title: "Ship it",
  });
  client.setQueryData(["github-link", GITHUB_PR_URL], {
    head: { sha: "abcdef" },
    merged: true,
    state: "closed",
    title: "Ship it",
  });
  client.setQueryData(["github-link-checks", GITHUB_PR_URL, "abcdef"], "success");
  client.setQueryData(["artifact", specDocument.id], specDocument);
  client.setQueryData(artifactBlocksQuery(specDocument.id).queryKey, [
    {
      from: 0,
      id: "block-1",
      references: { asks: 1, comments: 1 },
      to: 17,
      token: "sha256:block-1",
      type: "paragraph",
    },
  ]);
  client.setQueryData(["artifact", specDocument.id, "text"], {
    markdown: "The live document",
    token: "sha256:spec-text",
    unsettled: true,
    version: null,
  });
  client.setQueryData(issueAsksQuery("CORE-1").queryKey, []);
  client.setQueryData(["artifact-reviews", "artifact-unreviewed"], []);
  client.setQueryData(["subscribers", "CORE-1"], []);
  configure?.(client);
  return client;
}

function drawSeeded(
  node: ReactNode,
  surface: Surface,
  configure?: (client: QueryClient) => void
): RenderResult {
  const client = createSeededClient(configure);
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>{surface === "inside" ? <NoTooltips>{node}</NoTooltips> : node}</MemoryRouter>
    </QueryClientProvider>
  );
}

function componentsIssue(
  components: IssueComponents,
  key = "CORE-1"
): Pick<
  IssueDetails,
  "components" | "components_reason_tree" | "key" | "project" | "status" | "title"
> {
  return {
    components,
    components_reason_tree: undefined,
    key,
    project: "CORE",
    status: "in_progress",
    title: "Issue",
  };
}

function blockAsk(id: string, blockId: string, question: string): Ask {
  return {
    ...openAsk({ id, question }),
    block_artifact: { id: specDocument.id, primary: true, slug: specDocument.slug },
    block_id: blockId,
  };
}

async function checkColour(
  key: string,
  surface: Surface,
  element: Element | null | undefined,
  entry: ColourEntry,
  checked: Map<string, Set<Surface>>,
  failures: string[]
): Promise<void> {
  if (element === null || element === undefined) {
    failures.push(`${key} (${surface}): mount did not draw its element`);
    return;
  }

  let surfaces = checked.get(key);
  if (surfaces === undefined) {
    surfaces = new Set();
    checked.set(key, surfaces);
  }
  surfaces.add(surface);

  const actualClasses = classOf(element);
  const colours: readonly { readonly colour: OnPageColour; readonly label: string }[] =
    surface === "outside"
      ? [entry, ...(entry.also ?? [])].map((ref) => ({
          colour: ref,
          label: ref.property === undefined ? ref.constant : `${ref.constant}.${ref.property}`,
        }))
      : asArray(entry.onPage).map((colour) => ({ colour, label: "onPage" }));
  for (const { colour, label } of colours) {
    const resolved = await resolveOnPageColour(colour);
    if (!resolved.ok) {
      failures.push(`${key} (${surface}): ${resolved.reason}`);
      continue;
    }
    const missing = tokens(resolved.value).filter((token) => !actualClasses.includes(token));
    if (missing.length > 0) {
      failures.push(
        `${key} (${surface}): expected ${label} (${resolved.value}), missing tokens [${missing.join(", ")}] in "${actualClasses.join(" ")}"`
      );
    }
  }

  if (entry.refusedAttr === "aria-disabled") {
    if (element.getAttribute("aria-disabled") !== "true") {
      failures.push(`${key} (${surface}): expected aria-disabled="true" to activate refused: look`);
    }
  } else if (entry.refusedAttr === "disabled") {
    if (!element.hasAttribute("disabled")) {
      failures.push(`${key} (${surface}): expected disabled attribute to activate refused: look`);
    }
  }
}

test("draws the named colour of each `colour` entry", async () => {
  const colourEntries = Object.entries(SHARED_CONTROL_HOLDERS).filter(
    (pair): pair is [string, ColourEntry] => pair[1].kind === "colour"
  );
  expect(colourEntries.length).toBeGreaterThan(0);

  const byKey = new Map<string, ColourEntry>(colourEntries);
  const checked = new Map<string, Set<Surface>>();
  const failures: string[] = [];

  const verify = async (key: string, surface: Surface, element: Element | null | undefined) => {
    const entry = byKey.get(key);
    if (entry === undefined) {
      failures.push(`${key}: not a colour entry in SHARED_CONTROL_HOLDERS`);
      return;
    }
    if (surface === "inside" && entry.onPage === undefined) return;
    await checkColour(key, surface, element, entry, checked, failures);
  };

  const user = userEvent.setup();
  answerStatesRequests(LISTENER);

  for (const surface of ["outside", "inside"] as const) {
    // 1. Core shared controls (ApprovalSteps, AssigneeControl, PriorityControl, ClaimChip,
    //    IssueComponentsLine, IssueLabels, IssuePriorityLine, AgentName, RouteReach, GitHubLink,
    //    Pill/LabelPill/StatusPill, CopyButton, PinButton, RefusableButton, ConnectionDot,
    //    MultiSelect, ApprovalChip pills).
    const view = drawSeeded(
      <>
        <div data-case="approval steps">
          <ApprovalSteps
            entries={[
              specEntry({ latest_version: 1, state: "awaiting", waiting_on: "human" }),
              { document: undefined, label: "Verification", step: "criteria" },
            ]}
            primaryArtifactId={SPEC_ID}
          />
        </div>
        <div data-case="approval pills">
          <ApprovalChip
            artifact={doc("pill-approved", "a.md", {
              latest_version: 3,
              state: "approved",
              version: 3,
            })}
          />
          <ApprovalChip
            artifact={doc("pill-awaiting", "b.md", { latest_version: 1, state: "awaiting" })}
          />
          <ApprovalChip
            artifact={doc("pill-changes", "c.md", {
              latest_version: 2,
              state: "changes_requested",
              version: 2,
            })}
          />
          <ApprovalChip
            artifact={doc("pill-stale", "d.md", { latest_version: 5, state: "stale", version: 3 })}
          />
        </div>
        <div data-case="assignee">
          <AssigneeControl assignee="alice@example.com" issueKey="CORE-1" />
        </div>
        <div data-case="unassigned">
          <AssigneeControl assignee={null} issueKey="CORE-2" />
        </div>
        <div data-case="P0">
          <PriorityControl issueKey="CORE-1" priority={issuePriority({ priority: 0 })} />
        </div>
        <div data-case="P1">
          <PriorityEditor
            issueKey="CORE-2"
            write={{ ...idlePriorityWrite, shown: issuePriority({ priority: 1 }) }}
          />
        </div>
        <div data-case="no priority">
          <PriorityControl issueKey="CORE-3" priority={issuePriority({ priority: null })} />
        </div>
        <div data-case="held">
          <ClaimChip claim={sessionClaim(LIVE_SESSION)} />
        </div>
        <div data-case="lapsed">
          <ClaimChip claim={sessionClaim(GONE_SESSION)} />
        </div>
        <div data-case="components">
          <IssueComponentsLine
            issue={componentsIssue({
              ids: ["dispatch-server"],
              inherited_from: "CORE-9",
              mode: "explicit",
              reason: null,
              unknown: ["old-queue"],
            })}
          />
        </div>
        <div data-case="not attached">
          <IssueComponentsLine
            issue={componentsIssue(
              { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
              "CORE-2"
            )}
          />
        </div>
        <div data-case="none attached">
          <IssueComponentsLine
            issue={componentsIssue(
              {
                ids: [],
                inherited_from: null,
                mode: "none",
                reason: "A process change",
                unknown: [],
              },
              "CORE-3"
            )}
          />
        </div>
        <div data-case="labels saving">
          <IssueLabels
            disabled={false}
            externalLinks={[]}
            labels={["api"]}
            onSave={async () => undefined}
            project="CORE"
            saving
          />
        </div>
        <div data-case="priorities">
          <IssuePriorityLine
            disabled={false}
            issue={{
              advances: [
                { id: "rocq-lean", inherited: false },
                { id: "evals-now", inherited: true },
              ],
              advances_revision: 1,
              key: "CORE-1",
            }}
          />
        </div>
        <div data-case="running">
          <AgentName actor={{ id: LIVE_SESSION, kind: "session" }} />
        </div>
        <div data-case="unresponsive">
          <AgentName actor={{ id: STALLED_SESSION, kind: "session" }} />
        </div>
        <div data-case="not running">
          <AgentName actor={{ id: GONE_SESSION, kind: "session" }} />
        </div>
        <div data-case="unresponsive note">
          <AgentUnresponsiveNote lastSeen={Date.now() - 10 * 60_000} state="unresponsive" />
        </div>
        <div data-case="route">
          <RouteReachUnknownMarker testId="route-unknown" />
          <UnresponsiveRouteMarker
            issue={{
              route: "role:reviewer",
              route_holder: STALLED_SESSION,
              route_status: "holder_unresponsive",
              route_status_reason: null,
            }}
          />
          <UnreachableRouteMarker
            issue={{
              route: "role:architect",
              route_holder: null,
              route_status: "no_holder",
              route_status_reason: null,
            }}
          />
        </div>
        <div data-case="github">
          <GitHubLink link={{ url: GITHUB_ISSUE_URL }} />
        </div>
        <div data-case="github pr">
          <GitHubLink link={{ url: GITHUB_PR_URL }} />
        </div>
        <div data-case="pills">
          <Pill>label</Pill>
          <LabelPill selected>selected</LabelPill>
          <StatusPill>in progress</StatusPill>
        </div>
        <div data-case="pins">
          <PinButton label="Unpin CORE-1" onClick={() => undefined} pinned />
          <PinButton label="Pin CORE-1" onClick={() => undefined} pinned={false} />
          <PinButton label="Pin this turn" onClick={() => undefined} pinned={false} quiet />
        </div>
        <div data-case="refusable">
          <RefusableButton refusal="Write a reason first.">Send</RefusableButton>
          <RefusableButton look="secondary-compact" refusal={null}>
            Attach
          </RefusableButton>
        </div>
        <div data-case="connection">
          <ConnectionDot connection="connected" pending={undefined} />
          <ConnectionDot connection="connecting" pending={undefined} />
          <ConnectionDot connection="failed" pending={undefined} />
          <ConnectionDot
            connection="offline"
            pending={{ count: 2, readOnly: false, rebuiltAt: undefined, stored: true }}
          />
        </div>
        <div data-case="copy icon">
          <CopyButton value="CORE-1" what="issue key" />
        </div>
        <div data-case="copy labelled">
          <CopyButton value="session-1" what="session ID">
            session-1
          </CopyButton>
        </div>
        <div data-case="repo">
          <RepoControl issueKey="CORE-2" project="CORE" repo={null} resolvedRepo="acme/web" />
        </div>
      </>,
      surface
    );

    const drawn = [view];
    const originalClipboard = navigator.clipboard;

    try {
      const root = view.container;
      await within(caseOf(root, "github")).findByText("open");
      await within(caseOf(root, "github pr")).findByText("merged");
      const checksMatcher = (_text: string, node: Element | null) =>
        node?.tagName === "SPAN" && /^checks:\s*success$/i.test(node.textContent ?? "");
      await within(caseOf(root, "github pr")).findByText(checksMatcher);
      // Only an answered states read draws a session unresponsive: the page's read is in before
      // the listener goes away below.
      await waitFor(() =>
        expect(root.querySelector('[data-agent-state="unresponsive"]')).not.toBeNull()
      );

      // Unknown agent state: the next states read, a lone name's in a client of its own, finds
      // the listener unreachable.
      answerRequests(
        http.get(
          "/api/v1/agents/states",
          () =>
            Response.json(
              { code: "UNAVAILABLE", error: "Envoy listener unreachable" },
              { status: 503 }
            ),
          { once: true }
        )
      );
      let unknownReads: QueryClient | undefined;
      const unknownAgent = drawSeeded(
        <AgentName actor={{ id: LIVE_SESSION, kind: "session" }} />,
        surface,
        (client) => {
          unknownReads = client;
        }
      );
      drawn.push(unknownAgent);
      await waitFor(() =>
        expect(
          unknownReads?.getQueryCache().find({ exact: false, queryKey: ["agent-states"] })?.state
            .status
        ).toBe("error")
      );
      expect(unknownAgent.container.querySelector('[data-agent-state="unknown"]')).not.toBeNull();
      await settleReads();

      // ApprovalSteps
      const steps = within(caseOf(root, "approval steps"));
      await verify(
        "ApprovalSteps chip",
        surface,
        steps.getByRole("button", { name: "Awaiting approval" })
      );
      await verify(
        "ApprovalSteps Not requested",
        surface,
        steps.getByText(surface === "inside" ? CONTROL_LABELS.not_requested : "Not requested")
      );
      await verify(
        "ApprovalSteps Approve",
        surface,
        steps.getByRole("button", { name: "Approve" })
      );
      await verify(
        "ApprovalSteps Request changes",
        surface,
        steps.getByRole("button", { name: "Request changes" })
      );

      // approvalPillClassName (5 states)
      const approvalPills = within(caseOf(root, "approval pills"));
      await verify(
        "approvalPillClassName approved",
        surface,
        approvalPills.getByRole("button", { name: "Approved v3" })
      );
      await verify(
        "approvalPillClassName awaiting",
        surface,
        approvalPills.getByRole("button", { name: "Awaiting approval" })
      );
      await verify(
        "approvalPillClassName changes_requested",
        surface,
        approvalPills.getByRole("button", { name: "Changes requested" })
      );
      await verify(
        "approvalPillClassName draft",
        surface,
        steps.getByText(surface === "inside" ? CONTROL_LABELS.not_requested : "Not requested")
      );
      await verify(
        "approvalPillClassName stale",
        surface,
        approvalPills.getByRole("button", { name: /^Approved v3 ·/ })
      );

      // AssigneeControl & PriorityControl: each badge is the shared list's trigger's (#3729)
      const badgeOf = (name: string, label: string) =>
        within(caseOf(root, name))
          .getByRole("button", { name: pickNamed(label) })
          .querySelector(":scope > span > span");
      await verify(
        "AssigneeControl badge, assigned",
        surface,
        badgeOf("assignee", "Assignee of CORE-1")
      );
      await verify(
        "AssigneeControl badge, unassigned",
        surface,
        badgeOf("unassigned", "Assignee of CORE-2")
      );
      await verify("PriorityControl badge, P0", surface, badgeOf("P0", "Priority of CORE-1"));
      await verify("PriorityControl badge, P1", surface, badgeOf("P1", "Priority of CORE-2"));
      await verify(
        "PriorityControl badge, none",
        surface,
        badgeOf("no priority", "Priority of CORE-3")
      );

      // ClaimChip
      await verify(
        "ClaimChip, held",
        surface,
        within(caseOf(root, "held")).getByTestId("issue-claim")
      );
      await verify(
        "ClaimChip, lapsed",
        surface,
        within(caseOf(root, "lapsed")).getByTestId("issue-claim")
      );

      // IssueComponentsLine
      const compScope = within(caseOf(root, "components"));
      await verify("IssueComponentsLine chip", surface, compScope.getByText("dispatch-server"));
      await verify(
        "IssueComponentsLine retired chip",
        surface,
        surface === "inside"
          ? compScope.getByText("old-queue").parentElement
          : compScope.getByText("retired: old-queue")
      );
      await verify(
        "IssueComponentsLine inherited from",
        surface,
        compScope.getByRole("link", { name: "CORE-9" }).parentElement
      );
      await verify(
        "IssueComponentsLine not attached",
        surface,
        within(caseOf(root, "not attached")).getByText(
          surface === "inside" ? CONTROL_LABELS.components_not_attached : "Not attached"
        )
      );
      await verify(
        "IssueComponentsLine none",
        surface,
        within(caseOf(root, "none attached")).getByText(/None —/)
      );

      // IssueLabels trigger (saving -> aria-disabled)
      await verify(
        "IssueLabels trigger",
        surface,
        within(caseOf(root, "labels saving")).getByRole("button")
      );

      // IssuePriorityLine (outside-only chips and trigger square)
      if (surface === "outside") {
        const advScope = within(caseOf(root, "priorities"));
        const ownLink = await advScope.findByRole("link", { name: /Rocq and Lean/ });
        await verify("IssuePriorityLine chip", surface, ownLink.firstElementChild);
        await verify(
          "IssuePriorityLine inherited chip",
          surface,
          advScope.getByRole("link", { name: /, inherited$/ }).firstElementChild
        );
        await verify(
          "IssuePriorityLine trigger square",
          surface,
          advScope.getByRole("button", { name: CONTROL_LABELS.edit_priorities }).firstElementChild
        );
      }

      // AgentName marks & AgentUnresponsiveNote
      await verify(
        "AgentName mark, running",
        surface,
        caseOf(root, "running").querySelector("[role='img']")
      );
      await verify(
        "AgentName mark, unresponsive",
        surface,
        caseOf(root, "unresponsive").querySelector("[role='img']")
      );
      await verify(
        "AgentName mark, not running",
        surface,
        caseOf(root, "not running").querySelector("[role='img']")
      );
      await verify(
        "AgentName mark, unknown",
        surface,
        unknownAgent.container.querySelector("[role='img']")
      );
      await verify(
        "AgentUnresponsiveNote",
        surface,
        within(caseOf(root, "unresponsive note")).getByTestId("agent-unresponsive")
      );

      // RouteReach markers
      const routeScope = within(caseOf(root, "route"));
      await verify("RouteReachUnknownMarker", surface, routeScope.getByTestId("route-unknown"));
      await verify(
        "UnresponsiveRouteMarker",
        surface,
        routeScope.getByTestId("issue-route-unresponsive")
      );
      await verify(
        "UnreachableRouteMarker",
        surface,
        routeScope.getByTestId("issue-route-unreachable")
      );

      // GitHubLink chips
      await verify("GitHubLink state", surface, within(caseOf(root, "github")).getByText("open"));
      await verify(
        "GitHubLink state, merged",
        surface,
        within(caseOf(root, "github pr")).getByText("merged")
      );
      await verify(
        "GitHubLink checks",
        surface,
        within(caseOf(root, "github pr")).getByText(checksMatcher)
      );

      // Pill / LabelPill / StatusPill
      const pillsScope = within(caseOf(root, "pills"));
      await verify("Pill", surface, pillsScope.getByText("label"));
      await verify("LabelPill, selected", surface, pillsScope.getByText("selected"));
      const statusEl = pillsScope.getByText("in progress");
      await verify("StatusPill", surface, statusEl);
      await verify("StatusPill dot", surface, statusEl.querySelector("span[aria-hidden='true']"));

      // PinButton
      const pinsScope = within(caseOf(root, "pins"));
      await verify(
        "PinButton, pinned",
        surface,
        pinsScope.getByRole("button", { name: "Unpin CORE-1" })
      );
      await verify(
        "PinButton, unpinned",
        surface,
        pinsScope.getByRole("button", { name: "Pin CORE-1" })
      );
      await verify(
        "PinButton, quiet",
        surface,
        pinsScope.getByRole("button", { name: "Pin this turn" })
      );

      // RefusableButton
      const refusableScope = within(caseOf(root, "refusable"));
      await verify(
        "RefusableButton primary",
        surface,
        refusableScope.getByRole("button", { name: "Send" })
      );
      await verify(
        "RefusableButton secondary-compact",
        surface,
        refusableScope.getByRole("button", { name: "Attach" })
      );

      // ConnectionDot
      const dots = within(caseOf(root, "connection")).getAllByRole("status");
      await verify("ConnectionDot connected", surface, dots[0]?.querySelector("span[aria-hidden]"));
      await verify(
        "ConnectionDot connecting",
        surface,
        dots[1]?.querySelector("span[aria-hidden]")
      );
      await verify("ConnectionDot failed", surface, dots[2]?.querySelector("span[aria-hidden]"));
      await verify("ConnectionDot offline", surface, dots[3]?.querySelector("span[aria-hidden]"));
      await verify(
        "ConnectionDot notice",
        surface,
        dots[3]?.querySelectorAll("span[aria-hidden]")[1]
      );

      // CopyButton copied & failed
      Object.defineProperty(navigator, "clipboard", {
        configurable: true,
        value: { writeText: async () => undefined },
      });
      await user.click(within(caseOf(root, "copy icon")).getByRole("button"));
      await within(caseOf(root, "copy icon")).findByText("Copied");
      await verify(
        "CopyButton copied",
        surface,
        caseOf(root, "copy icon").querySelector("[aria-live]")
      );

      Object.defineProperty(navigator, "clipboard", {
        configurable: true,
        value: { writeText: async () => Promise.reject(new Error("denied")) },
      });
      await user.click(within(caseOf(root, "copy labelled")).getByRole("button"));
      await within(caseOf(root, "copy labelled")).findByText(/Copy failed/);
      await verify(
        "CopyButton failed",
        surface,
        caseOf(root, "copy labelled").querySelector("[aria-live]")
      );

      // RepoControl refusal: outside `NoTooltips` the repository is the shared list (#3729), which
      // refuses a name that is not owner/name, written with Enter in its text box, in the open
      // list; inside it is the box, which draws the refusal as an alert beside it.
      const repoScope = within(caseOf(root, "repo"));
      if (surface === "outside") {
        const repoTrigger = repoScope.getByRole("button", {
          name: pickNamed("Repository of CORE-2"),
        });
        await user.click(repoTrigger);
        await user.keyboard("nope{Enter}");
        await settleReads();
        await verify(
          "RepoControl refusal",
          surface,
          within(panelOf(repoTrigger)).getByText("Write the repository as owner/name.")
        );
      } else {
        const repoInput = repoScope.getByRole("combobox", { name: "Repository of CORE-2" });
        await user.type(repoInput, "nope{Enter}");
        await verify("RepoControl refusal", surface, repoScope.getByRole("alert"));
      }
    } finally {
      Object.defineProperty(navigator, "clipboard", {
        configurable: true,
        value: originalClipboard,
      });
      for (const each of drawn) undraw(each);
    }

    // 2. MultiSelect (active row, detail, refusal, empty)
    const pickers = drawSeeded(
      <>
        <MultiSelect
          emptyMessage="No labels yet."
          error="Labels must be 1–40 characters."
          label="Labels"
          onChange={() => undefined}
          onOpenChange={() => undefined}
          open
          optionDetail={(value) => (value === "api" ? "3" : undefined)}
          options={["api", "docs"]}
          searchLabel="Search labels"
          selected={["docs"]}
        />
        <MultiSelect
          emptyMessage="No topics yet."
          label="Topics"
          onChange={() => undefined}
          onOpenChange={() => undefined}
          open
          options={[]}
          searchLabel="Search topics"
          selected={[]}
        />
      </>,
      surface
    );
    try {
      const body = within(pickers.baseElement);
      const listbox = body.getByRole("listbox", { name: "Labels options" });
      const [active] = within(listbox).getAllByRole("option");
      await verify("MultiSelect row, active", surface, active);
      await verify(
        "MultiSelect option detail",
        surface,
        active ? within(active).getByText("3") : null
      );
      await verify(
        "MultiSelect refusal",
        surface,
        body.getByText("Labels must be 1–40 characters.")
      );
      await verify("MultiSelect empty", surface, body.getByText("No topics yet."));
    } finally {
      undraw(pickers);
    }

    // 3. Refusal lines on IssuePriorityLine & IssueComponentsLine
    answerRequests(
      http.get("/api/v1/priorities", () =>
        Response.json({ code: "INTERNAL", error: "the priorities read failed" }, { status: 500 })
      ),
      http.patch("/api/v1/issues/:key", () =>
        Response.json({ code: "INVALID_ISSUE", error: "refused by server" }, { status: 422 })
      )
    );
    const unreadPriorities = drawSeeded(
      <IssuePriorityLine
        disabled={false}
        issue={{
          advances: [{ id: "priority-1", inherited: false }],
          advances_revision: 1,
          key: "CORE-1",
        }}
      />,
      surface,
      (client) => {
        client.removeQueries({ queryKey: prioritiesQuery().queryKey });
      }
    );
    try {
      await verify(
        "IssuePriorityLine priorities unread",
        surface,
        await within(unreadPriorities.container).findByRole("alert")
      );
    } finally {
      undraw(unreadPriorities);
    }

    answerRequests(http.get("/api/v1/priorities", () => Response.json(priorities)));

    const lineRefusals = drawSeeded(
      <>
        <div data-case="not saved">
          <IssuePriorityLine
            disabled={false}
            issue={{
              advances: [{ id: "rocq-lean", inherited: false }],
              advances_revision: 1,
              key: "CORE-2",
            }}
          />
        </div>
        <div data-case="comp refusal">
          <IssueComponentsLine
            issue={componentsIssue(
              {
                ids: [],
                inherited_from: null,
                mode: "none",
                reason: "A process change",
                unknown: [],
              },
              "CORE-3"
            )}
          />
        </div>
      </>,
      surface
    );
    try {
      const notSaved = within(caseOf(lineRefusals.container, "not saved"));
      await user.click(notSaved.getByRole("button", { name: CONTROL_LABELS.edit_priorities }));
      await user.click(
        await within(lineRefusals.baseElement).findByRole("option", { selected: true })
      );
      await user.keyboard("{Escape}");
      await verify(
        "IssuePriorityLine not saved",
        surface,
        await notSaved.findByText("refused by server")
      );

      const compRefusal = within(caseOf(lineRefusals.container, "comp refusal"));
      await user.click(await compRefusal.findByRole("button", { name: /components of CORE-3/i }));
      const body = within(lineRefusals.baseElement);
      await user.click(
        await body.findByRole("option", { name: "dispatch-server · Dispatch server" })
      );
      body.getByRole("combobox", { name: "Search components" }).focus();
      await user.keyboard("{Escape}");
      await verify("IssueComponentsLine refusal", surface, await compRefusal.findByRole("alert"));
    } finally {
      undraw(lineRefusals);
    }

    // 4. ApprovalChip dialogs (loading, unread, no reviews, request refused, request button)
    answerRequests(
      http.get("/api/v1/artifacts/:id/reviews", ({ params }) => {
        if (params.id === "artifact-loading") return new Promise<Response>(() => undefined);
        if (params.id === "artifact-unread") {
          return Response.json(
            { code: "INTERNAL", error: "the reviews read failed" },
            { status: 500 }
          );
        }
        return Response.json([]);
      }),
      http.post("/api/v1/artifacts/:id/reviews", () =>
        Response.json({ code: "INVALID_REVIEW", error: "refused by server" }, { status: 422 })
      )
    );
    const approvedV3 = { latest_version: 3, state: "approved", version: 3 } as const;
    const chipDialogs = drawSeeded(
      <>
        <div data-case="request">
          <ApprovalChip
            artifact={doc("artifact-req", "notes.md", {
              latest_version: 3,
              state: "changes_requested",
              version: 3,
            })}
            variant="header"
          />
        </div>
        <div data-case="loading">
          <ApprovalChip artifact={doc("artifact-loading", "notes.md", approvedV3)} />
        </div>
        <div data-case="unread">
          <ApprovalChip artifact={doc("artifact-unread", "notes.md", approvedV3)} />
        </div>
        <div data-case="empty">
          <ApprovalChip artifact={doc("artifact-unreviewed", "notes.md", approvedV3)} />
        </div>
      </>,
      surface
    );
    try {
      for (const [state, key, words] of [
        ["loading", "ApprovalChip reviews loading", "Loading reviews…"],
        ["unread", "ApprovalChip reviews unread", "Could not load reviews."],
        ["empty", "ApprovalChip no reviews", "No reviews yet."],
      ] as const) {
        const chip = within(caseOf(chipDialogs.container, state));
        await user.click(chip.getByRole("button", { name: "Approved v3" }));
        const dialog = await chip.findByRole("dialog", { name: "Reviews" });
        await verify(key, surface, await within(dialog).findByText(words));
        await user.click(within(dialog).getByRole("button", { name: "Close" }));
      }
      const req = within(caseOf(chipDialogs.container, "request"));
      await user.click(req.getByRole("button", { name: "Request changes" }));
      const dialog = await req.findByRole("dialog", { name: "Request changes" });
      const dialogScope = within(dialog);
      const sendBtn = dialogScope.getByRole("button", { name: "Request changes" });
      await verify("ApprovalChip request Request changes", surface, sendBtn);
      await user.type(dialogScope.getByRole("textbox", { name: "Reason" }), "Tighten the intro.");
      await user.click(sendBtn);
      await verify("ApprovalChip request refused", surface, await dialogScope.findByRole("alert"));
    } finally {
      undraw(chipDialogs);
    }

    // 5. ProofDocument (open decisions count, block references count, repair/rebuild/load failures)
    const refHandler = http.get("/api/v1/references", () =>
      Response.json({ edges: [], node: graphNode({ id: "ask-1", kind: "ask" }) })
    );
    answerRequests(
      http.get("/api/v1/artifacts/:id/text", () =>
        Response.json({
          markdown: "The live document",
          token: "sha256:spec-text",
          unsettled: true,
          version: null,
        })
      ),
      refHandler,
      ...documentSurfaceHandlers()
    );
    const docDecisions = drawSeeded(proofDocument(), surface, (client) => {
      client.setQueryData(issueAsksQuery("CORE-1").queryKey, [
        { ...blockAsk("ask-b1", "b-1", "Should we ship?"), last_reply: null },
        { ...blockAsk("ask-b2", "b-2", "Which region?"), last_reply: null },
      ]);
    });
    try {
      const scope = within(docDecisions.container);
      const nav = await scope.findByRole("navigation", { name: "Open decisions" });
      await verify("ProofDocument open decisions", surface, nav.querySelector("span"));
      await verify(
        "ProofDocument block references",
        surface,
        await scope.findByRole("button", { name: "2 references on block" })
      );
    } finally {
      undraw(docDecisions);
    }

    answerRequests(
      http.get("/api/v1/artifacts/:id/text", () =>
        Response.json(
          { code: "DOC_SCHEMA", error: "The document holds a node outside its schema." },
          { status: 409 }
        )
      ),
      refHandler,
      ...documentSurfaceHandlers()
    );
    const docRepair = drawSeeded(proofDocument(), surface, (client) => {
      client.removeQueries({ queryKey: ["artifact", specDocument.id, "text"] });
    });
    try {
      await verify(
        "ProofDocument repair refusal",
        surface,
        await within(docRepair.container).findByText(
          "The document holds a node outside its schema."
        )
      );
    } finally {
      undraw(docRepair);
    }

    answerRequests(
      http.get("/api/v1/artifacts/:id/text", () =>
        Response.json(
          { code: "DOCUMENT_UNLOADABLE", error: "The stored history cannot load." },
          { status: 409 }
        )
      ),
      http.post("/api/v1/artifacts/:id/rebuild", () =>
        Response.json(
          { code: "REBUILD_REFUSED", error: "The history cannot be rebuilt now." },
          { status: 422 }
        )
      ),
      refHandler,
      ...documentSurfaceHandlers()
    );
    const confirmSpy = spyOn(window, "confirm").mockReturnValue(true);
    const docRebuild = drawSeeded(proofDocument(), surface, (client) => {
      client.removeQueries({ queryKey: ["artifact", specDocument.id, "text"] });
    });
    try {
      const scope = within(docRebuild.container);
      await verify(
        "ProofDocument rebuild refusal",
        surface,
        await scope.findByText("The stored history cannot load.")
      );
      await user.click(scope.getByRole("button", { name: "Rebuild from the latest version" }));
      await verify(
        "ProofDocument rebuild failure",
        surface,
        await scope.findByText("The history cannot be rebuilt now.")
      );
    } finally {
      undraw(docRebuild);
      confirmSpy.mockRestore();
    }

    answerRequests(
      http.get("/api/v1/artifacts/:id/text", () =>
        Response.json({ code: "PROXY_NOT_FOUND", error: "proxy not found" }, { status: 404 })
      ),
      refHandler,
      ...documentSurfaceHandlers()
    );
    const docUnloaded = drawSeeded(proofDocument(), surface, (client) => {
      client.removeQueries({ queryKey: ["artifact", specDocument.id, "text"] });
    });
    try {
      await verify(
        "ProofDocument load failure",
        surface,
        await within(docUnloaded.container).findByText(
          "This document could not load: proxy not found"
        )
      );
    } finally {
      undraw(docUnloaded);
    }

    const question = openAsk({ id: `ask-colour-${surface}`, options: [] });
    const questionCard = drawSeeded(
      <>
        <div data-case="card">
          <AskCard
            ask={question}
            getAskThread={async () => threadOf(question)}
            initialThread={threadOf(question)}
          />
        </div>
        <div data-case="hand-on">
          <AskHandOn ask={question} assignee={null} />
        </div>
      </>,
      surface
    );
    try {
      await settleReads();
      const card = within(caseOf(questionCard.container, "card"));
      const article = card.getByRole("article");
      await verify("AskCard card", surface, article);
      await verify("AskCard bullet", surface, article.querySelector("[data-ask-bullet] > i"));
      await verify("AskCard kind", surface, card.getByText("question", { exact: true }));
      const handOn = within(caseOf(questionCard.container, "hand-on")).getByRole("button", {
        name: pickNamed("Hand this question to"),
      });
      await verify("AskCard hand-on badge", surface, handOn.querySelector(":scope > span > span"));
      await verify("AskCard Answer", surface, card.getByRole("button", { name: "Answer" }));
      await user.click(card.getByRole("button", { name: "More actions" }));
      await verify(
        "AskCard Ask back",
        surface,
        await within(document.body).findByRole("menuitem", { name: "Ask back" })
      );
      await user.keyboard("{Escape}");
      await user.type(card.getByRole("textbox", { name: "Your answer" }), "Which one?");
      await user.click(card.getByRole("button", { name: "Answer" }));
      await verify(
        "AskCard Ask back instead",
        surface,
        await card.findByRole("button", { name: "Ask back instead" })
      );
      await verify(
        "AskCard Answer with it anyway",
        surface,
        card.getByRole("button", { name: "Answer with it anyway" })
      );
    } finally {
      undraw(questionCard);
    }

    // Closed card reusing the draft typed above -> AskCard unsent answer note
    const closed = openAsk({
      id: `ask-colour-${surface}`,
      resolution: {
        actor: { id: "alice", kind: "user" },
        at: "2026-10-08T03:00:00Z",
        kind: "retracted",
        reason: "Superseded.",
      },
      state: "resolved",
    });
    const unsentView = drawSeeded(
      <>
        <div data-case="unsent answer">
          <AskCard
            ask={closed}
            getAskThread={async () => threadOf(closed)}
            initialThread={threadOf(closed)}
          />
        </div>
        <div data-case="unsent reply">
          <UnsentReply text="Ship it after the freeze." />
        </div>
      </>,
      surface
    );
    try {
      await settleReads();
      await verify(
        "AskCard urgency notch",
        surface,
        unsentView.container.querySelector("[data-ask-urgency-notch]")
      );
      const unsentAnswerBox = within(caseOf(unsentView.container, "unsent answer")).getByTestId(
        "ask-unsent-answer"
      );
      await verify("AskCard unsent answer note", surface, unsentAnswerBox.querySelector("p"));
      const unsentReplyBox = within(caseOf(unsentView.container, "unsent reply")).getByTestId(
        "ask-unsent-reply"
      );
      await verify("AskThread unsent reply note", surface, unsentReplyBox.querySelector("p"));
    } finally {
      undraw(unsentView);
    }

    // Compact high-urgency approval ask + submit hint + question changed + changing Cancel
    const approval = openAsk({
      approval: {
        artifact_id: "artifact-1",
        documents: null,
        name: "spec.md",
        requested_version: 12,
        version: 12,
      },
      approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec-md" },
      id: `ask-approval-${surface}`,
      kind: "approval",
      options: [{ label: "Approve" }, { label: "Request changes" }],
      question: "Approve spec.md (version 12)?",
      urgency: "high",
    });
    const edited = openAsk({ id: `ask-edited-${surface}` });
    const recorded = openAsk({
      answer: { at: "2026-10-08T01:00:00Z", selected: ["Ship"], text: "First note", user: "alice" },
      id: `ask-changing-${surface}`,
      state: "answered",
    });
    const compactRecord = openAsk({
      answer: { at: "2026-10-08T01:00:00Z", selected: ["Ship"], text: null, user: "alice" },
      id: `ask-compact-record-${surface}`,
      state: "answered",
      urgency: "high",
    });
    answerAskAnswers().mockImplementation(async () => {
      throw new ApiError(409, { code: "ASK_EDITED", error: "question changed" });
    });
    const moreCards = drawSeeded(
      <>
        <div data-case="compact">
          <AskCard
            ask={approval}
            getAskThread={async () => threadOf(approval)}
            initialThread={threadOf(approval)}
            variant="compact"
          />
        </div>
        <div data-case="compact record">
          <AskCard
            ask={compactRecord}
            getAskThread={async () => threadOf(compactRecord)}
            initialThread={threadOf(compactRecord)}
            variant="compact"
          />
        </div>
        <div data-case="edited">
          <AskCard
            ask={edited}
            getAskThread={async () => threadOf(edited)}
            initialThread={threadOf(edited)}
          />
        </div>
        <div data-case="changing">
          <AskCard
            ask={recorded}
            getAskThread={async () => threadOf(recorded)}
            initialThread={threadOf(recorded)}
            mode="change"
          />
        </div>
      </>,
      surface
    );
    try {
      await settleReads();
      const compact = within(caseOf(moreCards.container, "compact"));
      const compactArticle = compact.getByRole("article");
      await verify("AskCard compact card", surface, compactArticle);
      await verify(
        "AskCard compact urgency notch",
        surface,
        caseOf(moreCards.container, "compact record").querySelector("[data-ask-urgency-notch]")
      );
      await user.click(await compact.findByRole("radio", { name: /Request changes/ }));
      await verify(
        "AskCard submit hint",
        surface,
        await compact.findByText(/^Add a reason to send/)
      );

      const editedScope = within(caseOf(moreCards.container, "edited"));
      await user.click(await editedScope.findByRole("radio", { name: "Ship" }));
      await user.click(editedScope.getByRole("button", { name: "Answer" }));
      await verify(
        "AskCard question changed",
        surface,
        await editedScope.findByText(/^This question changed while you were answering/)
      );

      await verify(
        "AskCard Cancel, changing an answer",
        surface,
        await within(caseOf(moreCards.container, "changing")).findByRole("button", {
          name: "Cancel",
        })
      );
    } finally {
      undraw(moreCards);
    }
  }

  for (const [key, entry] of colourEntries) {
    const surfaces = checked.get(key);
    if (surfaces === undefined || !surfaces.has("outside")) {
      failures.push(`${key}: never verified on outside surface`);
    }
    if (entry.onPage !== undefined && (surfaces === undefined || !surfaces.has("inside"))) {
      failures.push(`${key}: never verified on inside (NoTooltips) surface`);
    }
  }

  if (failures.length > 0) {
    throw new Error(
      `H2 colour assertions failed (${failures.length} problems):\n${failures.map((f) => `  - ${f}`).join("\n")}`
    );
  }
});
