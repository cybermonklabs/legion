import type { GraphEdge } from "@legion/contracts";
import { issueProject } from "../../web/src/lib/issue-key";
import {
  devSignInCookie,
  parseReferencesAnswer,
  refusalCode,
  sourceProject,
} from "../referenced-by-reading";
import {
  FIRST_STAND_IN,
  madeDocumentBlocks,
  PRIVATE_STAND_IN,
  type SeedEntry,
  seedPlan,
  withoutSpecAttachment,
} from "./plan";
import { type LinkCounts, type LinkSource, linkCounts, linkSources } from "./production";
import { churnUntil, type TuplesLog, type TuplesReport, type TuplesRound } from "./tuples";

export interface SourceDocument {
  readonly project: string;
  readonly own: boolean;
  readonly links: number;
  readonly blocks: number | null;
}

export interface DocumentCount {
  readonly project: string;
  readonly own: boolean;
  readonly links: number;
  readonly production: number | null;
  readonly document: string | null;
  readonly preview: number | null;
  readonly verdict: "met" | "short";
}

export interface SpecCount {
  readonly production: number | null;
  readonly preview: number;
  readonly verdict: "met" | "short";
}

export interface TopUp {
  readonly document: string;
  readonly added: number;
  readonly written: boolean;
}

export class Refused extends Error {}

export class Preview {
  constructor(
    readonly base: URL,
    private readonly cookie: string
  ) {}

  static async signIn(base: URL, login: string): Promise<Preview> {
    return new Preview(base, await devSignInCookie(base, login));
  }

  async status(path: string): Promise<number> {
    const response = await fetch(new URL(`/api/v1/${path}`, this.base), {
      headers: { Cookie: this.cookie },
    });
    await response.body?.cancel();
    return response.status;
  }

  send(method: string, path: string, body?: object): Promise<unknown> {
    return this.request(method, `/api/v1/${path}`, body);
  }

  async projects(): Promise<readonly unknown[]> {
    const rows: unknown[] = [];
    for (;;) {
      const answer = await this.request("GET", `/api/v2/projects?limit=200&offset=${rows.length}`);
      if (
        typeof answer !== "object" ||
        answer === null ||
        !("items" in answer && Array.isArray(answer.items)) ||
        !("total" in answer && typeof answer.total === "number")
      ) {
        throw new Error("the preview's project list holds no projects");
      }
      rows.push(...answer.items);
      if (answer.items.length === 0 || rows.length >= answer.total) return rows;
    }
  }

  createProject(project: object): Promise<unknown> {
    return this.request("POST", "/api/v2/projects", project);
  }

  writeLens(issue: string, lens: object): Promise<unknown> {
    return this.request("POST", `/api/v2/issues/${issue}/lenses`, lens);
  }

  private async request(method: string, route: string, body?: object): Promise<unknown> {
    const response = await fetch(new URL(route, this.base), {
      body: body === undefined ? undefined : JSON.stringify(body),
      headers: {
        Cookie: this.cookie,
        ...(body === undefined
          ? {}
          : { "Content-Type": "application/json", Origin: this.base.origin }),
      },
      method,
    });
    const text = await response.text();
    if (!response.ok) {
      const code = refusalCode(text) ?? "";
      throw new Refused(`${method} ${route.split("?")[0]}: ${response.status} ${code}`.trimEnd());
    }
    return text === "" ? undefined : JSON.parse(text);
  }

  async references(key: string): Promise<GraphEdge[]> {
    return parseReferencesAnswer(
      await this.send("GET", `references?${new URLSearchParams({ to: `dispatch://${key}` })}`)
    );
  }

  async blocks(id: string): Promise<number> {
    const answer = await this.send("GET", `artifacts/${id}/blocks`);
    if (!Array.isArray(answer)) throw new Error("the preview's blocks of a document are no list");
    return answer.length;
  }

  async token(id: string): Promise<string> {
    const answer = await this.send("GET", `artifacts/${id}/text`);
    if (typeof answer === "object" && answer !== null && "token" in answer) {
      const { token } = answer;
      if (typeof token === "string" && token !== "") return token;
    }
    throw new Error("the preview's text of a document names no token");
  }

  async lensKind(): Promise<string> {
    const answer = await this.request("GET", "/api/v2/schema");
    const first =
      typeof answer === "object" &&
      answer !== null &&
      "lens_kinds" in answer &&
      Array.isArray(answer.lens_kinds)
        ? (answer.lens_kinds[0] as unknown)
        : undefined;
    if (
      typeof first === "object" &&
      first !== null &&
      "id" in first &&
      typeof first.id === "string"
    ) {
      return first.id;
    }
    throw new Error("the preview's lens catalogue holds no kind");
  }
}

export function createdKey(answer: unknown): string {
  if (typeof answer === "object" && answer !== null && "key" in answer) {
    const { key } = answer;
    if (typeof key === "string") return key;
  }
  throw new Error("the create's answer names no key");
}

export function createdSpec(answer: unknown): string {
  if (typeof answer === "object" && answer !== null && "primary_artifact_id" in answer) {
    const { primary_artifact_id: id } = answer;
    if (typeof id === "string" && id !== "") return id;
  }
  throw new Error("the issue's answer names no spec");
}

function createdDocument(answer: unknown): { id: string; slug: string } {
  const artifact =
    typeof answer === "object" && answer !== null && "artifact" in answer
      ? answer.artifact
      : undefined;
  if (typeof artifact === "object" && artifact !== null && "id" in artifact && "slug" in artifact) {
    const { id, slug } = artifact;
    if (typeof id === "string" && typeof slug === "string") return { id, slug };
  }
  throw new Error("the upload's answer names no document");
}

function linkParagraphs(key: string, count: number, from = 0): string[] {
  return Array.from({ length: count }, (_, index) => `Link ${from + index + 1}: dispatch://${key}`);
}

function documentText(links: readonly string[], blocks: number): string {
  const plain = Array.from(
    { length: Math.max(0, blocks - links.length) },
    (_, index) => `Seeded paragraph ${index + 1}, which names no issue.`
  );
  const text = [...links, ...plain].join("\n\n");
  return text === "" ? "A document the seeder wrote." : text;
}

export async function createStandIn(
  preview: Preview,
  position: number,
  specBlocks: number
): Promise<string> {
  return createdKey(
    await preview.send("POST", "issues", {
      force: true,
      project: FIRST_STAND_IN,
      spec: documentText([], specBlocks),
      title: `Stand-in issue ${position + 1} of the seeded preview`,
    })
  );
}

export async function specCount(
  preview: Preview,
  standIn: string,
  production: number | null
): Promise<SpecCount> {
  const held = await preview.blocks(createdSpec(await preview.send("GET", `issues/${standIn}`)));
  return {
    preview: held,
    production,
    verdict: production !== null && held >= production ? "met" : "short",
  };
}

const ASK_OPTIONS = 8;

const BODY_PARAGRAPHS = 400;

const WRITTEN_KINDS = new Set([
  "document block",
  "comment block",
  "message block",
  "ask part",
  "attached document",
  "child issue",
  "blocker",
  "part_of from lens",
]);

export interface Seeding {
  readonly written: { on: string; links: Record<string, number> }[];
  readonly unwritten: { project: string; kind: string; links: number }[];
  readonly refusals: string[];
}

export async function writePlan(
  preview: Preview,
  standIn: string,
  plan: readonly SeedEntry[],
  sourceIssue: (project: string) => Promise<string>,
  run: string
): Promise<Seeding> {
  const seeding: Seeding = { refusals: [], unwritten: [], written: [] };
  let documents = 0;
  let lensKind: string | undefined;
  const document = async (on: string, links: number, blocks: number) => {
    documents += 1;
    return createdDocument(
      await preview.send("POST", `issues/${on}/artifacts`, {
        content: documentText(linkParagraphs(standIn, links), blocks),
        name: `seeded-${standIn.toLowerCase()}-${run.toLowerCase()}-${documents}.md`,
      })
    );
  };
  for (const entry of plan) {
    try {
      const { links } = entry;
      const on = async () => (entry.own ? standIn : await sourceIssue(entry.project));
      for (const [kind, count] of Object.entries(links)) {
        if (!WRITTEN_KINDS.has(kind)) {
          seeding.unwritten.push({ kind, links: count, project: entry.project });
        }
      }
      const attached = links["attached document"] ?? 0;
      const blocks = links["document block"] ?? 0;
      if (attached > 0) {
        for (let index = 0; index < attached; index++) {
          const held = index === 0 ? blocks : 0;
          await document(standIn, held, index === 0 ? Math.max(entry.blocks, held) : 0);
          seeding.written.push({
            links: { "attached document": 1, ...(held > 0 ? { "document block": held } : {}) },
            on: standIn,
          });
        }
      } else if (blocks > 0) {
        const where = await on();
        await document(where, blocks, Math.max(entry.blocks, blocks));
        seeding.written.push({
          links: {
            ...(where === standIn ? { "attached document": 1 } : {}),
            "document block": blocks,
          },
          on: where,
        });
      }
      for (const [kind, path] of [
        ["comment block", "comments"],
        ["message block", "messages"],
      ] as const) {
        const count = links[kind] ?? 0;
        for (let from = 0; from < count; from += BODY_PARAGRAPHS) {
          const paragraphs = linkParagraphs(standIn, Math.min(BODY_PARAGRAPHS, count - from), from);
          const where = await on();
          await preview.send("POST", `issues/${where}/${path}`, { body: paragraphs.join("\n\n") });
          seeding.written.push({ links: { [kind]: paragraphs.length }, on: where });
        }
      }
      const parts = links["ask part"] ?? 0;
      for (let from = 0; from < parts; from += ASK_OPTIONS + 1) {
        const [question, ...options] = linkParagraphs(
          standIn,
          Math.min(ASK_OPTIONS + 1, parts - from),
          from
        ) as [string, ...string[]];
        const where = await on();
        await preview.send("POST", `issues/${where}/asks`, {
          options: options.map((label) => ({ label })),
          question: `A seeded question. ${question}`,
        });
        seeding.written.push({ links: { "ask part": options.length + 1 }, on: where });
      }
      for (let index = 0; index < (links["child issue"] ?? 0); index++) {
        const made = createdKey(
          await preview.send("POST", "issues", {
            force: true,
            parent: standIn,
            project: entry.project,
            title: `A child of ${standIn} the seeder wrote`,
          })
        );
        seeding.written.push({ links: { "child issue": 1 }, on: made });
      }
      for (let index = 0; index < (links.blocker ?? 0); index++) {
        const made = createdKey(
          await preview.send("POST", "issues", {
            blocked_by: [standIn],
            force: true,
            project: entry.project,
            title: `An issue blocked by ${standIn} the seeder wrote`,
          })
        );
        seeding.written.push({ links: { blocker: 1 }, on: made });
      }
      for (let index = 0; index < (links["part_of from lens"] ?? 0); index++) {
        lensKind ??= await preview.lensKind();
        await preview.writeLens(standIn, {
          kind: lensKind,
          on: `dispatch://${standIn}`,
          verdict: "A seeded lens on the stand-in.",
        });
        seeding.written.push({ links: { "part_of from lens": 1 }, on: standIn });
      }
    } catch (error) {
      if (!(error instanceof Refused)) throw error;
      seeding.refusals.push(error.message);
    }
  }
  return seeding;
}

function pairDocuments(
  standIn: string,
  documents: readonly SourceDocument[],
  edges: readonly GraphEdge[]
): (LinkSource | undefined)[] {
  const name = new RegExp(
    `/artifact/seeded-${standIn.toLowerCase()}-([0-9]{8}t[0-9]{6}z)-([0-9]+)-md(?:-[0-9]+)?$`
  );
  const written = linkSources(edges, standIn)
    .flatMap((source) => {
      const read = name.exec(source.key);
      return read === null ? [] : [{ n: Number(read[2]), run: read[1] as string, source }];
    })
    .sort((a, b) => (a.run < b.run ? -1 : a.run > b.run ? 1 : a.n - b.n));
  const mirrors = new Map<string, LinkSource[]>();
  for (const { source } of written) {
    const group = `${source.project}\n${source.own}`;
    const queue = mirrors.get(group) ?? [];
    queue.push(source);
    mirrors.set(group, queue);
  }
  return documents.map((document) => mirrors.get(`${document.project}\n${document.own}`)?.shift());
}

export async function documentCounts(
  preview: Preview,
  standIn: string,
  documents: readonly SourceDocument[],
  edges: readonly GraphEdge[]
): Promise<DocumentCount[]> {
  const mirrors = pairDocuments(standIn, documents, edges);
  const counts: DocumentCount[] = [];
  for (const [index, document] of documents.entries()) {
    const mirror = mirrors[index];
    const held = mirror?.document === undefined ? null : await preview.blocks(mirror.document);
    counts.push({
      document: mirror?.key ?? null,
      links: document.links,
      own: document.own,
      preview: held,
      production: document.blocks,
      project: document.project,
      verdict:
        held !== null && document.blocks !== null && held >= document.blocks ? "met" : "short",
    });
  }
  return counts;
}

export function privateExcerptMentions(edges: readonly GraphEdge[]): number {
  const documents = new Set<string>();
  for (const edge of edges) {
    const { excerpt, kind, node } = edge;
    if (
      kind === "mentions" &&
      node.kind === "block" &&
      node.document !== undefined &&
      sourceProject(edge) === PRIVATE_STAND_IN &&
      (excerpt?.block_id ?? "") !== ""
    ) {
      documents.add(node.document);
    }
  }
  return documents.size;
}

async function appendBlocks(preview: Preview, id: string, count: number): Promise<void> {
  await preview.send("POST", `artifacts/${id}/edits`, {
    ops: [
      {
        after: "end",
        markdown: Array.from(
          { length: count },
          (_, index) => `Added paragraph ${index + 1}, which names no issue.`
        ).join("\n\n"),
        op: "insert",
      },
    ],
    summary: "Blocks the production document this one stands in for gained since it was written.",
  });
}

export async function topUpDocuments(options: {
  readonly preview: Preview;
  readonly standIn: string;
  readonly documents: readonly SourceDocument[];
  readonly counts: readonly DocumentCount[];
  readonly edges: readonly GraphEdge[];
  readonly sourceIssue: (project: string) => Promise<string>;
  readonly run: string;
  readonly from: number;
  readonly say: (line: string) => void;
}): Promise<TopUp[]> {
  const { preview, standIn } = options;
  const mirrors = pairDocuments(standIn, options.documents, options.edges);
  const toppedUp: TopUp[] = [];
  let n = options.from;
  for (const [index, count] of options.counts.entries()) {
    if (count.verdict === "met" || count.production === null) continue;
    const wanted = Math.max(count.production, count.links);
    const mirror = mirrors[index];
    try {
      if (mirror?.document !== undefined) {
        const added = wanted - (count.preview ?? 0);
        await appendBlocks(preview, mirror.document, added);
        toppedUp.push({ added, document: mirror.key, written: false });
        continue;
      }
      n += 1;
      const on = count.own ? standIn : await options.sourceIssue(count.project);
      const { slug } = createdDocument(
        await preview.send("POST", `issues/${on}/artifacts`, {
          content: documentText(linkParagraphs(standIn, count.links), wanted),
          name: `seeded-${standIn.toLowerCase()}-${options.run.toLowerCase()}-${n}.md`,
        })
      );
      toppedUp.push({
        added: wanted,
        document: `dispatch://${on}/artifact/${slug}`,
        written: true,
      });
    } catch (error) {
      if (!(error instanceof Refused)) throw error;
      options.say(`refused ${error.message}`);
    }
  }
  return toppedUp;
}

export async function topUpSpec(
  preview: Preview,
  standIn: string,
  spec: SpecCount
): Promise<TopUp | undefined> {
  if (spec.verdict === "met" || spec.production === null) return undefined;
  const added = spec.production - spec.preview;
  const id = createdSpec(await preview.send("GET", `issues/${standIn}`));
  await appendBlocks(preview, id, added);
  return { added, document: `dispatch://${standIn}/spec`, written: false };
}

export async function ensureProjects(preview: Preview, projects: readonly string[]): Promise<void> {
  const rows = await preview.projects();
  const held = new Set(
    rows.flatMap((row: unknown) =>
      typeof row === "object" && row !== null && "key" in row && typeof row.key === "string"
        ? [row.key]
        : []
    )
  );
  for (const project of projects) {
    if (project === "-" || held.has(project)) continue;
    await preview.createProject({ key: project, name: `Stand-in ${project}` });
  }
}

const TUPLES_WAIT_MS = 180_000;

const CHURN_ROUNDS = 200;

async function writeTuples(
  preview: Preview,
  log: Pick<TuplesLog, "next">,
  standIn: string,
  target: number,
  changeOnce: boolean,
  on: () => Promise<string>,
  decoy: string,
  churn: number,
  run: string
): Promise<{ before: number; last: number; rounds: TuplesRound[] }> {
  let last: { id: string; name: string } | undefined;
  return churnUntil({
    changeOnce,
    nextTuples: () => log.next(standIn, TUPLES_WAIT_MS),
    rounds: CHURN_ROUNDS,
    target,
    write: async (round) => {
      const where = await on();
      const name = `tuples-${standIn.toLowerCase()}-${run.toLowerCase()}-${round + 1}.md`;
      const { id } = createdDocument(
        await preview.send("POST", `issues/${where}/artifacts`, {
          content: linkParagraphs(standIn, churn).join("\n\n"),
          name,
        })
      );
      const moving = last;
      last = { id, name };
      if (moving === undefined) return { removed: 0, retargeted: 0, written: churn };
      const moved = Math.floor(churn / 4);
      await preview.send("POST", `issues/${where}/artifacts`, {
        content: [
          ...linkParagraphs(decoy, moved),
          ...linkParagraphs(standIn, churn - moved, moved),
        ].join("\n\n"),
        name: moving.name,
        precondition: { document: await preview.token(moving.id) },
      });
      return { removed: moved, retargeted: moved, written: churn };
    },
  });
}

export interface StandInSeeding {
  readonly before: LinkCounts;
  readonly documents: readonly SourceDocument[];
  readonly seeding: Seeding;
  readonly tuples: TuplesReport;
}

export async function seedStandIn(options: {
  readonly preview: Preview;
  readonly production: { blocks(id: string): Promise<number | null> };
  readonly log: Pick<TuplesLog, "next"> | undefined;
  readonly standIn: string;
  readonly made: boolean;
  readonly sources: readonly LinkSource[];
  readonly counts: LinkCounts;
  readonly target: number;
  readonly sourceIssue: (project: string) => Promise<string>;
  readonly decoy: string;
  readonly churn: number;
  readonly run: string;
  readonly say: (line: string) => void;
}): Promise<StandInSeeding> {
  const { preview, standIn, target } = options;
  const before = linkCounts(await preview.references(standIn));
  const sources = withoutSpecAttachment(options.sources);
  const blocks = new Map<string, number | null>();
  for (const source of sources) {
    const { document, links } = source;
    if ((links["document block"] ?? 0) + (links["attached document"] ?? 0) === 0) continue;
    if (document === undefined) blocks.set(source.key, madeDocumentBlocks(source) ?? null);
    else blocks.set(source.key, await options.production.blocks(document));
  }
  const blocksOf = (source: LinkSource) => blocks.get(source.key) ?? 0;
  const plan = seedPlan(sources, options.counts, before, blocksOf);
  options.say(`${standIn} lacks ${plan.length} sources`);
  const seeding = await writePlan(preview, standIn, plan, options.sourceIssue, options.run);
  for (const refusal of seeding.refusals) options.say(`refused ${refusal}`);
  const tuples: TuplesReport =
    target > 0 && options.log !== undefined
      ? {
          target,
          ...(await writeTuples(
            preview,
            options.log,
            standIn,
            target,
            options.made,
            () => options.sourceIssue(FIRST_STAND_IN),
            options.decoy,
            options.churn,
            options.run
          )),
        }
      : { before: null, last: null, rounds: [], target };
  const fresh = { "attached document": { [issueProject(standIn)]: 1 } };
  const documents = seedPlan(sources, options.counts, fresh, blocksOf)
    .filter(({ links }) => (links["document block"] ?? 0) + (links["attached document"] ?? 0) > 0)
    .map((entry) => ({
      blocks: blocks.get(entry.key) ?? null,
      links: entry.links["document block"] ?? 0,
      own: entry.own,
      project: entry.project,
    }));
  return { before, documents, seeding, tuples };
}
