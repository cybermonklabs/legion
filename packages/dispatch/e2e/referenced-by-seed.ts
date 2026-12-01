/** The issue the browser rows of an issue's Referenced by read, and the reading of its list that
 *  each row holds the page to: the rows a surface draws, taken from today's whole read
 *  (`GET /api/v1/references?to=<the issue>`) by the rules `ReferencedBy.tsx` takes them by.
 *
 *  The seed is the one the server's own cases read (`refs/referenced_by_test.go`'s first case),
 *  written through the API as a person and a session write it, so its rows stand where those
 *  writes put them. Newest first, the issue is cited by:
 *
 *  - a message of the citing issue (OPS);
 *  - the issue's own ask, comment and message, which the new page's Details leaves out;
 *  - a project document of alice's whose one block is reserved for her, so bob reads no row of it;
 *  - an ask of the citing issue whose question and one option cite it, two parts of one ask that
 *    one write dates alike;
 *  - an issue that waits on it and a child of it, the one's link dated as the other's;
 *  - a document attached to the issue that also cites it from a block, whose two rows stand apart:
 *    its attachment is dated before the wide document's rows and the child below, its block after;
 *  - a document of the citing issue whose `WIDE_BLOCKS` blocks each cite it, which stand on both
 *    sides of the first page's end on every surface and for every reader;
 *  - a child of the issue, the time the attachment above is dated by;
 *  - `CITING_COMMENTS` comments of bob's on the citing issue;
 *  - and the issue's own spec, attached to it.
 *
 *  Three facts no write of the API can make are written in SQL, each as small as it can be: the
 *  reservation of the block, as e2e/graph-store.e2e.ts reserves a comment (the node row's
 *  visibility and the base attribute that row projects), and two dates. The server stamps each
 *  write's `created_at` itself, so two links of two sources at one instant, and two links of one
 *  source with another source's between them, can only be fixtured on the rows that date them
 *  (`setCreatedAt`, e2e/seed.ts, says the same of comments). The seed then reads the list back as
 *  both readers and refuses one that does not hold what the rows read it for.
 *
 *  It also names what the rows of `e2e/referenced-by-pages.e2e.ts` and
 *  `e2e/referenced-by-as-main.main-bundle.e2e.ts` find the list by on the page: the panel of each
 *  surface, the control under its rows, and the routes of the paged read and its count.
 *
 *  This module, `e2e/act-clocks.ts` and `e2e/referenced-by-pages.e2e.ts` import only what the
 *  merge base of the paging holds, since one of the rows is run there too and must fail on what it
 *  asserts rather than on an import. */
import type { GraphReferences } from "../web/src/api/types";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import { isBlockItemKind } from "../web/src/features/refs/block-reference";
import {
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  createProjectDocument,
  userHeaders,
} from "./api";
import { openIssueDetails } from "./issue-details";
import { gotoIssue, openDetails } from "./issue-page";
import { marginSection } from "./issue-page-h";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, type Locator, type Page, type TestInfo } from "./test";

/** One edge of the whole read, with its excerpt's tree. */
export type WholeEdge = NonNullable<GraphReferences["edges"]>[number];

/** Where the list is drawn: today's issue page's header, or the new page's Details, which leaves
 *  out what the issue's own asks, comments and messages cite of it. */
export type ListSurface = "details" | "header";

/** The two people the rows read the list as: alice, who wrote the reserved block, and bob. */
export const READERS = ["alice", "bob"] as const;

/** How many rows a surface draws at a time, and a page of its read holds. */
export const PAGE_ROWS = 20;

/** The route of one page of an issue's Referenced by list as one surface draws it. */
export const PAGE_ROUTE = "/api/v1/reference-rows";

/** The route of the list's count, which the new page reads beside its first page. */
export const COUNT_ROUTE = "/api/v1/reference-row-count";

/** The selector of the list's panel on each surface: today's header's Details, and the References
 *  section of the new page's Details. */
export const LIST_PANELS = {
  details: '[data-margin-section="references"] section[aria-label="Referenced by"]',
  header: '[data-testid="issue-header"] section[aria-label="Referenced by"]',
} as const satisfies Record<ListSurface, string>;

/** The selector, within the list's panel, of the control under its rows that draws the next ones:
 *  today's header's own, a button of the panel itself, or Details' Show more, on a line of its own
 *  under the rows. An excerpt's own Show more, which a long one draws, stands inside a row and is
 *  neither. */
export const LIST_SHOW_MORE = {
  details: ":scope > div > button",
  header: ":scope > button",
} as const satisfies Record<ListSurface, string>;

/** The width the project reads at: a phone's for `iphone`, and 1440 px for `chromium`. */
export function widthOf(testInfo: TestInfo): number {
  return testInfo.project.name === "iphone" ? 390 : 1440;
}

/** Opens `surface`'s Details of `seeded` and answers the control of Referenced by, once it is on
 *  screen and before it is pressed. `query`, where given, is appended to the new page's path. */
export async function listControl(
  page: Page,
  seeded: ReferencedBySeed,
  surface: ListSurface,
  query = ""
): Promise<Locator> {
  const name = new RegExp(`^${PROPERTY_LABELS.referenced_by}`, "u");
  let control: Locator;
  if (surface === "header") {
    await page.goto(`/issues/${seeded.issue}`);
    await openIssueDetails(page);
    control = page.getByTestId("issue-header").getByRole("button", { name });
  } else {
    await gotoIssue(page, `/issues/${seeded.issue}${query}`);
    await openDetails(page);
    control = marginSection(page, "references").getByRole("button", { name });
  }
  await expect(control, `${surface} draws no control of Referenced by`).toBeVisible();
  return control;
}

/** Opens `surface`'s list of `seeded` on `page` and answers its panel once visible. */
export async function openList(
  page: Page,
  seeded: ReferencedBySeed,
  surface: ListSurface,
  query = ""
): Promise<Locator> {
  const control = await listControl(page, seeded, surface, query);
  await control.click();
  const panel = page.locator(LIST_PANELS[surface]);
  await expect(panel, `${surface} opened no Referenced by`).toBeVisible();
  return panel;
}

/** The blocks of the wide document, each of which cites the issue: more than the surface's rows
 *  before it on any list leave between its first row and the first page's end. */
const WIDE_BLOCKS = 16;

/** bob's comments on the citing issue, each of which cites the issue: enough that every list holds
 *  three pages. */
const CITING_COMMENTS = 25;

/** The fewest rows a list of the seed holds, for any surface and reader: three pages. */
const FEWEST_ROWS = 2 * PAGE_ROWS + 5;

/** The edge kinds and citing node kinds the seed writes, every one of which today's list draws
 *  (`drawsEdge`, `ReferencedBy.tsx`): the seed reads the whole list back and refuses any other, so
 *  the rows read here are the rows the page draws. */
const SEEDED_EDGE_KINDS: readonly string[] = ["attached_to", "blocked_by", "child_of", "mentions"];
const SEEDED_NODE_KINDS: readonly string[] = [
  "artifact",
  "ask",
  "block",
  "comment",
  "issue",
  "message",
];

export interface ReferencedBySeed {
  /** The issue every row reads the list of. */
  readonly issue: string;
  /** Its `dispatch://` reference, which every read of the list names as `to`. */
  readonly reference: string;
  /** The issue whose comments, ask, message and wide document cite it. */
  readonly citing: string;
}

/** The ask, comment or message a block node of no document is a block of, else null
 *  (`blockItem`, `ReferencedBy.tsx`). */
function blockItem(node: WholeEdge["node"]): WholeEdge["node"]["parent"] {
  return node.kind === "block" && node.document === undefined && isBlockItemKind(node.parent?.kind)
    ? node.parent
    : null;
}

/** The source the list draws `edge` under (`groupBySource`, `ReferencedBy.tsx`). */
function sourceOf(edge: WholeEdge): string {
  return (
    edge.node.document ??
    blockItem(edge.node)?.ref ??
    edge.node.ref ??
    `${edge.node.kind}:${edge.node.id}`
  );
}

/** What tells one row of a list from every other (the key `ReferencedBy.tsx` draws a row by). */
export function rowKey(edge: WholeEdge): string {
  return `${edge.node.kind}:${edge.node.id}:${edge.kind}:${edge.direction}:${edge.block?.id ?? ""}`;
}

/** The rows `surface` draws of the whole read's `edges` of `issue`, in the order it draws them:
 *  the edges it lists, each source in the place of its first edge and its edges in their order. */
export function surfaceRows(
  edges: readonly WholeEdge[],
  issue: string,
  surface: ListSurface
): WholeEdge[] {
  const sources = new Map<string, WholeEdge[]>();
  for (const edge of edges) {
    if (!SEEDED_EDGE_KINDS.includes(edge.kind) || !SEEDED_NODE_KINDS.includes(edge.node.kind)) {
      continue;
    }
    // The new page's Details leaves out a row whose citing item is an ask, comment or message of
    // the issue itself (`listedEdges`, `ReferencedBy.tsx`).
    const item = blockItem(edge.node) ?? edge.node;
    if (surface === "details" && isBlockItemKind(item.kind) && edge.node.issue_key === issue) {
      continue;
    }
    const source = sourceOf(edge);
    sources.set(source, [...(sources.get(source) ?? []), edge]);
  }
  return [...sources.values()].flat();
}

/** Today's whole read of what references `reference`, as `login` reads it, with the trees of its
 *  excerpts as the page asks for them. */
export async function wholeList(reference: string, login: string): Promise<WholeEdge[]> {
  const url = new URL("/api/v1/references", baseUrl);
  url.searchParams.set("to", reference);
  const response = await fetch(url, {
    headers: { ...(await userHeaders(login)), "Dispatch-Trees": "1" },
  });
  if (!response.ok) {
    throw new Error(`GET ${url} as ${login} answered ${response.status}: ${await response.text()}`);
  }
  return ((await response.json()) as GraphReferences).edges ?? [];
}

/** The time of an edge, for an order: the server's text dates every edge to the microsecond, and
 *  a tie is read on that text rather than on this. */
function timeOf(edge: WholeEdge): number {
  return Date.parse(edge.created_at);
}

/** Writes the seed and reads it back as both readers, refusing a list that does not hold what the
 *  rows read it for. */
export async function seedReferencedBy(): Promise<ReferencedBySeed> {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Operations" });
  const issue = await createIssue({ project: "CORE", title: "The issue every surface lists" });
  const reference = `dispatch://${issue.key}`;
  const citing = await createIssue({ project: "OPS", title: "The issue that cites it" });
  await Promise.all(
    Array.from({ length: CITING_COMMENTS }, (_, index) =>
      createComment(
        citing.key,
        { body: `Comment ${index + 1} of the citing issue reads ${reference} today.` },
        { login: "bob" }
      )
    )
  );
  const child = await createIssue({ parent: issue.key, project: "CORE", title: "Its first child" });
  await createIssueArtifact(citing.key, {
    content: Array.from(
      { length: WIDE_BLOCKS },
      (_, index) => `Paragraph ${index + 1} of the wide document reads ${reference} too.\n`
    ).join("\n"),
    name: "wide.md",
  });
  const attached = await createIssueArtifact(issue.key, {
    content: `The attached document reads ${reference} as well.\n`,
    name: "attached.md",
  });
  const waiting = await createIssue({
    blocked_by: [issue.key],
    project: "CORE",
    title: "An issue that waits on it",
  });
  const second = await createIssue({
    parent: issue.key,
    project: "CORE",
    title: "Its second child",
  });
  await createAsk(citing.key, {
    options: [
      { description: `Ship after ${reference} lands.`, label: "Wait" },
      { description: "Ship without waiting.", label: "Ship" },
    ],
    question: `First, does ${reference} decide it?`,
  });
  const reserved = await createProjectDocument("OPS", {
    content: `These notes read ${reference} for alice alone.\n`,
    name: "private-notes.md",
  });
  await createMessage(issue.key, { body: `The issue's own message reads ${reference}.` });
  await createComment(issue.key, { body: `The issue's own comment reads ${reference}.` });
  await createAsk(issue.key, { question: `Does the issue's own ask read ${reference}?` });
  await createMessage(citing.key, { body: `The citing issue's message reads ${reference} last.` });

  const reservedBlocks = `(select from_node from block_refs
     where artifact_id = ${sqlLiteral(reserved.artifact.id)}::uuid
       and to_kind = 'issue' and to_id = ${sqlLiteral(issue.key)})`;
  await sql(
    // The waiting issue's link is dated as the second child's: two sources at one instant.
    `update issue_links set created_at = (select created_at from issues where key = ${sqlLiteral(second.key)})
     where issue_key = ${sqlLiteral(waiting.key)} and kind = 'blocked_by' and target_key = ${sqlLiteral(issue.key)}`,
    // The attached document's attachment is dated before the first child, so its block's row,
    // written after the wide document's, and its attachment's stand on either side of them.
    `update artifacts set created_at = (select created_at - interval '1 millisecond' from issues where key = ${sqlLiteral(child.key)})
     where id = ${sqlLiteral(attached.artifact.id)}::uuid`,
    // The private notes' block as an author-private write stores it: the node reserved for its
    // author, and the base attribute that node row projects.
    `update graph_nodes set visibility = 'author' where kind = 'block' and id in ${reservedBlocks}`,
    `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
     select kind, id, 'visibility', 'value', 'author', now(), made_by, 0, null, true
     from graph_nodes where kind = 'block' and id in ${reservedBlocks}`
  );
  const reservations = await sql(
    `select count(*) from graph_nodes where kind = 'block' and visibility = 'author' and id in ${reservedBlocks}`
  );
  if (reservations.trim() !== "1") {
    throw new Error(
      `the private notes' blocks that cite ${issue.key} are ${reservations.trim()} reserved nodes of the store, not one`
    );
  }
  const seeded = { citing: citing.key, issue: issue.key, reference };
  await expectSeedRead(seeded);
  return seeded;
}

/** Refuses a seed whose list, read back as each reader, is not the one the rows read: of the kinds
 *  the page draws, the reserved row alice's alone, three pages on every surface, a source on both
 *  sides of the first page's end, two sources at one instant, an ask's two parts at one instant,
 *  and a source whose rows stand on both sides of another's. */
async function expectSeedRead(seeded: ReferencedBySeed): Promise<void> {
  const refuse = (what: string): never => {
    throw new Error(`the seed of ${seeded.issue}'s Referenced by: ${what}`);
  };
  const alice = await wholeList(seeded.reference, "alice");
  const bob = await wholeList(seeded.reference, "bob");
  const alicesKeys = new Set(alice.map(rowKey));
  const bobsKeys = new Set(bob.map(rowKey));
  const alicesAlone = [...alicesKeys].filter((key) => !bobsKeys.has(key));
  const bobsAlone = [...bobsKeys].filter((key) => !alicesKeys.has(key));
  if (alicesAlone.length !== 1 || !alicesAlone[0]?.startsWith("block:") || bobsAlone.length > 0) {
    refuse(
      `alice alone reads [${alicesAlone.join(", ")}] and bob alone [${bobsAlone.join(", ")}], where the one block reserved for alice is the one difference`
    );
  }
  for (const [login, edges] of [
    ["alice", alice],
    ["bob", bob],
  ] as const) {
    const undrawn = edges.filter(
      (edge) =>
        !SEEDED_EDGE_KINDS.includes(edge.kind) || !SEEDED_NODE_KINDS.includes(edge.node.kind)
    );
    if (undrawn.length > 0) {
      refuse(`${login} reads edges of kinds it wrote none of: ${undrawn.map(rowKey).join(", ")}`);
    }
    for (const surface of ["header", "details"] as const) {
      const rows = surfaceRows(edges, seeded.issue, surface);
      const where = `${login}'s ${surface} list`;
      if (rows.length < FEWEST_ROWS) refuse(`${where} holds ${rows.length} rows, not three pages`);
      const last = rows[PAGE_ROWS - 1];
      const next = rows[PAGE_ROWS];
      if (last === undefined || next === undefined || sourceOf(last) !== sourceOf(next)) {
        refuse(`${where} holds no source on both sides of its first page's end`);
      }
    }
    const header = surfaceRows(edges, seeded.issue, "header");
    const tied = header.some((edge, index) =>
      header.some(
        (other, at) =>
          at > index && other.created_at === edge.created_at && sourceOf(other) !== sourceOf(edge)
      )
    );
    if (!tied) refuse(`${login}'s list holds no two sources with one created_at`);
    const parts = header.filter(
      (edge) => blockItem(edge.node)?.kind === "ask" && edge.node.issue_key === seeded.citing
    );
    if (parts.length !== 2 || parts[0]?.created_at !== parts[1]?.created_at) {
      refuse(
        `${login}'s list holds ${parts.length} parts of the citing ask, not two at one instant`
      );
    }
    const interleaved = header.some((edge) => {
      const own = header.filter((other) => sourceOf(other) === sourceOf(edge));
      const first = Math.min(...own.map(timeOf));
      const latest = Math.max(...own.map(timeOf));
      return header.some(
        (other) =>
          sourceOf(other) !== sourceOf(edge) && timeOf(other) > first && timeOf(other) < latest
      );
    });
    if (!interleaved) refuse(`${login}'s list holds no source whose rows stand around another's`);
  }
}
