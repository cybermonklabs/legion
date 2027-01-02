import type { GraphReferences } from "@legion/contracts";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import {
  blockItem,
  citesFromIssueConversation,
  edgesBySource,
  referencedByRowKey,
  sourceKey,
} from "../web/src/features/refs/referenced-by-keys";
import {
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  putProjectAccessPerson,
  userHeaders,
} from "./api";
import { holdRequests } from "./held-press";
import { issueFootReferences } from "./issue-details";
import { gotoIssue } from "./issue-page";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, type Locator, type Page, type Request, type TestInfo } from "./test";

export type WholeEdge = NonNullable<GraphReferences["edges"]>[number];

export type ListSurface = "details" | "header";

export const READERS = ["alice", "bob"] as const;

export type Reader = (typeof READERS)[number];

export const PAGE_ROWS = 20;

export const PAGE_ROUTE = "/api/v2/reference-rows";

export const COUNT_ROUTE = "/api/v2/reference-row-count";

const PRIVATE_PROJECT = "PRIV";

export const LIST_PANEL =
  '[data-testid="issue-foot-references"] section[aria-label="Referenced by"]';

export const LIST_ROWS = ":scope > ul > li > ul > li";

export const LIST_SHOW_MORE = ":scope > div > button";

export function widthOf(testInfo: TestInfo): number {
  return testInfo.project.name === "iphone" ? 390 : 1440;
}

export async function listControl(
  page: Page,
  seeded: ReferencedBySeed,
  surface: ListSurface
): Promise<Locator> {
  if (surface === "header") await page.goto(`/issues/${seeded.issue}`);
  else await gotoIssue(page, `/issues/${seeded.issue}?issue_page=new`);
  const control = issueFootReferences(page).getByRole("button", {
    name: new RegExp(`^${PROPERTY_LABELS.referenced_by}`, "u"),
  });
  await expect(control, `${surface} draws no control of Referenced by`).toBeVisible();
  return control;
}

export async function openList(
  page: Page,
  seeded: ReferencedBySeed,
  surface: ListSurface
): Promise<Locator> {
  const control = await listControl(page, seeded, surface);
  await control.click();
  const panel = page.locator(LIST_PANEL);
  await expect(panel, `${surface} opened no Referenced by`).toBeVisible();
  return panel;
}

export function readsAPage(request: Request): boolean {
  return new URL(request.url()).pathname === PAGE_ROUTE;
}

export function linkOfRow(row: Locator): Locator {
  return row.locator("xpath=ancestor::*[@data-reference-card]").getByRole("link").first();
}

export async function readAgainForAnAccessChange(page: Page, drawn: Locator): Promise<void> {
  const pages = await holdRequests(page, "GET", /reference-rows/u, readsAPage);
  await putProjectAccessPerson(PRIVATE_PROJECT, "bob@example.com", { login: "alice" });
  await expect(drawn, "the change of access dropped no row").toHaveCount(0);
  await pages.release();
}

const WIDE_BLOCKS = 16;

const CITING_COMMENTS = 25;

const FEWEST_ROWS = 2 * PAGE_ROWS + 5;

const SEEDED_EDGE_KINDS: readonly string[] = [
  "attached_to",
  "blocked_by",
  "child_of",
  "mentions",
  "part_of",
];
const SEEDED_NODE_KINDS: readonly string[] = [
  "artifact",
  "ask",
  "block",
  "comment",
  "issue",
  "lens",
  "message",
];

export interface ReferencedBySeed {
  readonly issue: string;
  readonly reference: string;
  readonly citing: string;
  readonly hidden: string;
}

export function withheldFrom(
  seeded: ReferencedBySeed,
  login: Reader
): (edge: WholeEdge) => boolean {
  const own = `dispatch://${seeded.hidden}`;
  return (edge) => {
    if (login === "alice") return false;
    const source = sourceKey(edge);
    return source === own || source.startsWith(`${own}/`);
  };
}

export function surfaceRows(
  edges: readonly WholeEdge[],
  issue: string,
  surface: ListSurface
): WholeEdge[] {
  const listed = edges.filter(
    (edge) =>
      SEEDED_EDGE_KINDS.includes(edge.kind) &&
      SEEDED_NODE_KINDS.includes(edge.node.kind) &&
      !(surface === "details" && citesFromIssueConversation(edge, issue))
  );
  return [...edgesBySource(listed).values()].flatMap((group) => group.edges);
}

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

export async function readerRows(
  seeded: ReferencedBySeed,
  login: Reader,
  surface: ListSurface
): Promise<WholeEdge[]> {
  const withheld = withheldFrom(seeded, login);
  return surfaceRows(await wholeList(seeded.reference, login), seeded.issue, surface).filter(
    (edge) => !withheld(edge)
  );
}

function timeOf(edge: WholeEdge): number {
  return Date.parse(edge.created_at);
}

export async function seedReferencedBy(): Promise<ReferencedBySeed> {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Operations" });
  await createProject({ key: PRIVATE_PROJECT, name: "Private" });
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
  const lens = await fetch(new URL(`/api/v2/issues/${issue.key}/lenses`, baseUrl), {
    body: JSON.stringify({ kind: "pre-mortem", on: reference, visibility: "author" }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  if (lens.status !== 201) {
    throw new Error(
      `POST of alice's reserved lens on ${issue.key} answered ${lens.status}: ${await lens.text()}`
    );
  }
  await lens.body?.cancel();
  await createMessage(issue.key, { body: `The issue's own message reads ${reference}.` });
  await createComment(issue.key, { body: `The issue's own comment reads ${reference}.` });
  await createAsk(issue.key, { question: `Does the issue's own ask read ${reference}?` });
  const hidden = await createIssue({
    blocked_by: [issue.key],
    project: PRIVATE_PROJECT,
    title: "A private issue that waits on it",
  });
  await createComment(hidden.key, { body: `The private issue's comment reads ${reference}.` });
  await createMessage(citing.key, { body: `The citing issue's message reads ${reference} last.` });

  await sql(
    `update stated_links set at = (select created_at from issues where key = ${sqlLiteral(second.key)})
     where from_kind = 'issue' and from_id = ${sqlLiteral(waiting.key)} and kind = 'needs'
       and to_kind = 'issue' and to_id = ${sqlLiteral(issue.key)}`,
    `update artifacts set created_at = (select created_at - interval '1 millisecond' from issues where key = ${sqlLiteral(child.key)})
     where id = ${sqlLiteral(attached.artifact.id)}::uuid`,
    `update projects set owner = 'alice', visibility = 'private' where key = ${sqlLiteral(PRIVATE_PROJECT)}`,
    `insert into project_access (project_key, principal_kind, principal, added_by)
     values (${sqlLiteral(PRIVATE_PROJECT)}, 'person', 'alice', '{"kind":"user","id":"alice"}')`
  );
  const seeded = { citing: citing.key, hidden: hidden.key, issue: issue.key, reference };
  await expectSeedRead(seeded, hidden.primary_artifact_id);
  return seeded;
}

async function documentStatus(id: string, login: string): Promise<number> {
  const response = await fetch(new URL(`/api/v1/artifacts/${encodeURIComponent(id)}`, baseUrl), {
    headers: await userHeaders(login),
  });
  await response.body?.cancel();
  return response.status;
}

async function expectSeedRead(seeded: ReferencedBySeed, hiddenDocument: string): Promise<void> {
  const refuse = (what: string): never => {
    throw new Error(`the seed of ${seeded.issue}'s Referenced by: ${what}`);
  };
  const statuses = {
    alice: await documentStatus(hiddenDocument, "alice"),
    bob: await documentStatus(hiddenDocument, "bob"),
  };
  if (statuses.alice !== 200 || statuses.bob !== 404) {
    refuse(
      `GET of the private issue ${seeded.hidden}'s spec answers alice ${statuses.alice} and bob ${statuses.bob}, where alice alone reads it`
    );
  }
  const whole = {
    alice: await wholeList(seeded.reference, "alice"),
    bob: await wholeList(seeded.reference, "bob"),
  };
  const hiddenRows = whole.alice.filter(withheldFrom(seeded, "bob"));
  const hiddenSources = new Set(hiddenRows.map(sourceKey));
  if (hiddenRows.length !== 2 || hiddenSources.size !== 2) {
    refuse(
      `alice reads ${hiddenRows.length} rows of ${hiddenSources.size} sources of the private project, where its issue and its comment's block are one row each`
    );
  }
  const listed = {
    alice: whole.alice,
    bob: whole.bob.filter((edge) => !withheldFrom(seeded, "bob")(edge)),
  };
  const alicesKeys = new Set(listed.alice.map(referencedByRowKey));
  const bobsKeys = new Set(listed.bob.map(referencedByRowKey));
  const alicesAlone = listed.alice
    .filter(
      (edge) => !bobsKeys.has(referencedByRowKey(edge)) && !hiddenSources.has(sourceKey(edge))
    )
    .map(referencedByRowKey);
  const bobsAlone = [...bobsKeys].filter((key) => !alicesKeys.has(key));
  if (alicesAlone.length !== 1 || !alicesAlone[0]?.startsWith("lens:") || bobsAlone.length > 0) {
    refuse(
      `alice alone reads [${alicesAlone.join(", ")}] and bob alone [${bobsAlone.join(", ")}] beside the private project's rows, where the one lens reserved for alice is the one difference`
    );
  }
  for (const login of READERS) {
    const edges = listed[login];
    const undrawn = edges.filter(
      (edge) =>
        !SEEDED_EDGE_KINDS.includes(edge.kind) || !SEEDED_NODE_KINDS.includes(edge.node.kind)
    );
    if (undrawn.length > 0) {
      refuse(
        `${login} reads edges of kinds it wrote none of: ${undrawn.map(referencedByRowKey).join(", ")}`
      );
    }
    for (const surface of ["header", "details"] as const) {
      const rows = surfaceRows(edges, seeded.issue, surface);
      const where = `${login}'s ${surface} list`;
      if (rows.length < FEWEST_ROWS) refuse(`${where} holds ${rows.length} rows, not three pages`);
      const [beforeLast, last, next] = rows.slice(PAGE_ROWS - 2, PAGE_ROWS + 1);
      if (
        beforeLast === undefined ||
        last === undefined ||
        next === undefined ||
        new Set([sourceKey(beforeLast), sourceKey(last), sourceKey(next)]).size !== 1
      ) {
        refuse(`${where} holds no source with two rows on its first page and one after it`);
      }
    }
    const header = surfaceRows(edges, seeded.issue, "header");
    const tied = header.some((edge, index) =>
      header.some(
        (other, at) =>
          at > index && other.created_at === edge.created_at && sourceKey(other) !== sourceKey(edge)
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
      const own = header.filter((other) => sourceKey(other) === sourceKey(edge));
      const first = Math.min(...own.map(timeOf));
      const latest = Math.max(...own.map(timeOf));
      return header.some(
        (other) =>
          sourceKey(other) !== sourceKey(edge) && timeOf(other) > first && timeOf(other) < latest
      );
    });
    if (!interleaved) refuse(`${login}'s list holds no source whose rows stand around another's`);
  }
}
