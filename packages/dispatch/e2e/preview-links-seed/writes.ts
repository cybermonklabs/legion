/** The seeder's writes to the preview, as one person: the stand-in issues and projects, each source
 *  a stand-in lacks, the rounds of block links that churn its tuples, and the blocks that bring a
 *  stand-in document or spec up to production's; and the reads of the preview that hold each of
 *  them against production's. */
import type { GraphEdge } from "../../web/src/api/types";
import { issueProject } from "../../web/src/lib/issue-key";
import { devSignInCookie, parseReferencesAnswer, refusalCode } from "../referenced-by-reading";
import { FIRST_STAND_IN, type SeedEntry, seedPlan } from "./plan";
import { type LinkCounts, type LinkSource, linkCounts, linkSources } from "./production";
import { churnUntil, type TuplesLog, type TuplesReport, type TuplesRound } from "./tuples";

/** One production source document the seeder mirrors: its stand-in project, whether it is the
 *  issue's own, its block links into the issue, and its blocks on production, null where
 *  production refused this pod the document. */
export interface SourceDocument {
  readonly project: string;
  readonly own: boolean;
  readonly links: number;
  readonly blocks: number | null;
}

/** A production source document's blocks against those of the stand-in document that holds them
 *  on the preview (`document`, its ref, null where the preview holds none), and `met` where the
 *  preview holds at least production's, or, where production refused the read, the linking
 *  blocks. */
export interface DocumentCount {
  readonly project: string;
  readonly own: boolean;
  readonly links: number;
  readonly production: number | null;
  readonly document: string | null;
  readonly preview: number | null;
  readonly verdict: "met" | "short";
}

/** The issue's own spec: production's blocks, null where production refused this pod the read,
 *  against those of the stand-in's own spec on the preview, and `met` where the preview holds at
 *  least production's. */
export interface SpecCount {
  readonly production: number | null;
  readonly preview: number;
  readonly verdict: "met" | "short";
}

/** What this run did to bring a stand-in document up to its production document's blocks: `added`
 *  blocks appended to the stand-in document `document`, or, where `written`, the stand-in document
 *  it wrote, holding `added` blocks. */
export interface TopUp {
  readonly document: string;
  readonly added: number;
  readonly written: boolean;
}

/** A write or read the preview refused: its status and its error's code, never the rest of its
 *  answer, which can quote what was written. */
export class Refused extends Error {}

/** The preview, read and written as one person. */
export class Preview {
  constructor(
    readonly base: URL,
    private readonly cookie: string
  ) {}

  static async signIn(base: URL, login: string): Promise<Preview> {
    return new Preview(base, await devSignInCookie(base, login));
  }

  /** The status the preview answers `path` with, its answer left unread. */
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

  /** How many blocks the document `id` holds. */
  async blocks(id: string): Promise<number> {
    const answer = await this.send("GET", `artifacts/${id}/blocks`);
    if (!Array.isArray(answer)) throw new Error("the preview's blocks of a document are no list");
    return answer.length;
  }

  /** The id of the first kind of the preview's lens catalogue, which only v2 reads. */
  async lensKind(): Promise<string> {
    const answer = await this.request("GET", "/api/v2/lens-kinds");
    const first =
      typeof answer === "object" &&
      answer !== null &&
      "items" in answer &&
      Array.isArray(answer.items)
        ? (answer.items[0] as unknown)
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

/** The `key` a create of an issue answered with. */
export function createdKey(answer: unknown): string {
  if (typeof answer === "object" && answer !== null && "key" in answer) {
    const { key } = answer;
    if (typeof key === "string") return key;
  }
  throw new Error("the create's answer names no key");
}

/** The id of the spec a create or a read of an issue answered with. */
export function createdSpec(answer: unknown): string {
  if (typeof answer === "object" && answer !== null && "primary_artifact_id" in answer) {
    const { primary_artifact_id: id } = answer;
    if (typeof id === "string" && id !== "") return id;
  }
  throw new Error("the issue's answer names no spec");
}

/** The id and the slug of the document an upload answered with (`{artifact, version}`). */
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

/** `count` paragraphs, each naming the issue `key`. */
function linkParagraphs(key: string, count: number, from = 0): string[] {
  return Array.from({ length: count }, (_, index) => `Link ${from + index + 1}: dispatch://${key}`);
}

/** The paragraphs of a document that holds `blocks` blocks, `links` first and every other one made
 *  words. */
function documentText(links: readonly string[], blocks: number): string {
  const plain = Array.from(
    { length: Math.max(0, blocks - links.length) },
    (_, index) => `Seeded paragraph ${index + 1}, which names no issue.`
  );
  const text = [...links, ...plain].join("\n\n");
  return text === "" ? "A document the seeder wrote." : text;
}

/** Makes the stand-in of production's key at `position`, an issue of `ACME` whose spec holds
 *  `specBlocks` blocks, those of production's issue's spec, none of them a link: a first run
 *  writes the links of production's spec into the stand-in as a document of their own, as
 *  `seedStandIn`'s plan for a new stand-in has them. */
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

/** The stand-in `standIn`'s own spec, its issue's primary document, read on the preview against
 *  `production`, the blocks of production's issue's spec. */
export async function specCount(
  preview: Preview,
  standIn: string,
  production: number | null
): Promise<SpecCount> {
  const held = await preview.blocks(createdSpec(await preview.send("GET", `issues/${standIn}`)));
  return { preview: held, production, verdict: held >= (production ?? 0) ? "met" : "short" };
}

/** An ask's options at most, so an ask holds its question and as many parts. */
const ASK_OPTIONS = 8;

/** The paragraphs of one comment or message at most. */
const BODY_PARAGRAPHS = 400;

/** The kinds the seeder writes; a link of any other kind is counted and not written. */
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

/** What the seeder wrote into one stand-in, or could not: each by its stand-in project and kind,
 *  never by production's source. */
export interface Seeding {
  readonly written: { on: string; links: Record<string, number> }[];
  readonly unwritten: { project: string; kind: string; links: number }[];
  readonly refusals: string[];
}

/** Writes each source of `plan` into the preview, as links into the stand-in issue `standIn`: a
 *  source of the issue's own on the stand-in, any other on `sourceIssue(project)`, an issue of its
 *  stand-in project, and a lens as a lens on the stand-in, of the first kind the preview's lens
 *  catalogue holds. */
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
        await preview.send("POST", `issues/${standIn}/lenses`, {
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

/** The stand-in document among the sources of `edges`, the links into the stand-in `standIn`, that
 *  holds the blocks of each of `documents`, production's source documents in the order a first run
 *  writes them; undefined where none does. Within each stand-in project, the issue's own documents
 *  apart from the others, the `n`th of `documents` is the `n`th document the seeder wrote, in the
 *  order it wrote them: a rerun writes none of them, so it finds them by their names. */
function pairDocuments(
  standIn: string,
  documents: readonly SourceDocument[],
  edges: readonly GraphEdge[]
): (LinkSource | undefined)[] {
  // The preview names a document by its name's slug, so `writePlan`'s
  // `seeded-<stand-in>-<run>-<n>.md` reads back as `…/artifact/seeded-<stand-in>-<run>-<n>-md`,
  // with `-<k>` after it where that slug was taken.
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

/** Each of `documents`, production's source documents of the stand-in `standIn` in the order a
 *  first run writes them, against the stand-in document that holds its blocks on the preview
 *  (`pairDocuments`), whose blocks it reads. */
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
      verdict: held !== null && held >= (document.blocks ?? document.links) ? "met" : "short",
    });
  }
  return counts;
}

/** Appends `count` paragraphs that name no issue to the end of the preview's document `id`. */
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

/** Brings each of `documents` that `counts`, read from `edges`, finds short of production's blocks
 *  up to them, since production moves after a run writes: a stand-in document that holds too few
 *  gets the blocks it lacks at its end, and a production document with none gets one, with its
 *  links and blocks, where a first run writes it, named after the `from` documents this run wrote
 *  so it sorts after every earlier one and the record pairs it. A refusal is said and passed over,
 *  and the record shows that document short. */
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
    if (count.verdict === "met") continue;
    const wanted = Math.max(count.production ?? count.links, count.links);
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

/** Brings the stand-in `standIn`'s own spec up to production's spec blocks where `spec`, read
 *  before, finds it short; undefined where it is met. */
export async function topUpSpec(
  preview: Preview,
  standIn: string,
  spec: SpecCount
): Promise<TopUp | undefined> {
  if (spec.verdict === "met") return undefined;
  const added = (spec.production ?? 0) - spec.preview;
  const id = createdSpec(await preview.send("GET", `issues/${standIn}`));
  await appendBlocks(preview, id, added);
  return { added, document: `dispatch://${standIn}/spec`, written: false };
}

/** Makes each of `projects` the preview lacks. */
export async function ensureProjects(preview: Preview, projects: readonly string[]): Promise<void> {
  const answer = await preview.send("GET", "projects");
  if (!Array.isArray(answer)) throw new Error("the preview's project list holds no projects");
  const held = new Set(
    answer.flatMap((row: unknown) =>
      typeof row === "object" && row !== null && "key" in row && typeof row.key === "string"
        ? [row.key]
        : []
    )
  );
  for (const project of projects) {
    if (project === "-" || held.has(project)) continue;
    await preview.send("POST", "projects", { key: project, name: `Stand-in ${project}` });
  }
}

/** How long the seeder waits for the next `PREVIEW-TUPLES` line of a stand-in: the Job prints one
 *  every 30 s, after the count's statement has run for each issue. */
const TUPLES_WAIT_MS = 180_000;

/** The most rounds of tuple writes for one stand-in. */
const CHURN_ROUNDS = 200;

/** Writes rounds of block links into `standIn` until the preview's count of its tuples reaches
 *  `target`, and, with `changeOnce`, until a round removes and retargets links: each round a
 *  document on the issue `on` answers whose `churn` paragraphs link the stand-in, and the last
 *  round's document again with a quarter of its links retargeted to `decoy`. */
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
  const names: string[] = [];
  return churnUntil({
    changeOnce,
    nextTuples: () => log.next(standIn, TUPLES_WAIT_MS),
    rounds: CHURN_ROUNDS,
    target,
    write: async (round) => {
      const where = await on();
      const name = `tuples-${standIn.toLowerCase()}-${run.toLowerCase()}-${round + 1}.md`;
      await preview.send("POST", `issues/${where}/artifacts`, {
        content: linkParagraphs(standIn, churn).join("\n\n"),
        name,
      });
      const last = names.at(-1);
      names.push(name);
      if (last === undefined) return { removed: 0, retargeted: 0, written: churn };
      const moved = Math.floor(churn / 4);
      await preview.send("POST", `issues/${where}/artifacts`, {
        content: [
          ...linkParagraphs(decoy, moved),
          ...linkParagraphs(standIn, churn - moved, moved),
        ].join("\n\n"),
        name: last,
      });
      return { removed: moved, retargeted: moved, written: churn };
    },
  });
}

/** What `seedStandIn` did for one stand-in: the preview's counts before it wrote, production's
 *  source documents in the order a first run writes them, its writes and its tuples. */
export interface StandInSeeding {
  readonly before: LinkCounts;
  readonly documents: readonly SourceDocument[];
  readonly seeding: Seeding;
  readonly tuples: TuplesReport;
}

/** Writes into the stand-in `standIn` the sources of production's (`sources` and `counts`, both
 *  under stand-in projects) the preview lacks, each source document holding at least the blocks
 *  `production` reads of it, then, where `target` names tuples, rounds of block links until `log`
 *  reads that many; a stand-in this run `made` also gets rounds until one removes and retargets
 *  links, as production's links were written and then removed or changed. A stand-in that holds
 *  every link gets no write, and one a run before made whose tuples meet the target no round, so
 *  a rerun reads production and the preview again and writes nothing. */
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
  const blocks = new Map<string, number | null>();
  for (const source of options.sources) {
    const { links } = source;
    if (source.document === undefined) continue;
    if ((links["document block"] ?? 0) + (links["attached document"] ?? 0) > 0) {
      blocks.set(source.key, await options.production.blocks(source.document));
    }
  }
  const blocksOf = (source: LinkSource) => blocks.get(source.key) ?? 0;
  const plan = seedPlan(options.sources, options.counts, before, blocksOf);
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
  // A first run's plan, for a new stand-in that holds one link, its spec attached to it: the
  // documents that run wrote, in the order it wrote them. It drops production's own spec where
  // only that attached link stands in for it, and keeps the spec where it also cites the issue.
  const fresh = { "attached document": { [issueProject(standIn)]: 1 } };
  const documents = seedPlan(options.sources, options.counts, fresh, blocksOf)
    .filter(({ links }) => (links["document block"] ?? 0) + (links["attached document"] ?? 0) > 0)
    .map((entry) => ({
      blocks: blocks.get(entry.key) ?? null,
      links: entry.links["document block"] ?? 0,
      own: entry.own,
      project: entry.project,
    }));
  return { before, documents, seeding, tuples };
}
