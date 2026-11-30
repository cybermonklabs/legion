/** `bun packages/dispatch/e2e/preview-links-seed.ts`: fill a preview's copy of issues up to the
 * links production holds into each of them, so a reading of the issue's Referenced by list on
 * the preview reads as many rows as production's.
 *
 *    DISPATCH_URL=... DISPATCH_TOKEN_FILE=... \
 *      bun packages/dispatch/e2e/preview-links-seed.ts <preview address> <KEY>... --login <login> \
 *      [--settle <seconds>]
 *
 * For each issue it counts the links into it by source kind (a document's block, a comment's
 * block, a message's block, an ask's part, an attached document, a child issue, a blocker, and
 * any other kind an answer holds, as `<edge kind> from <node kind>`) and by the source's project,
 * from `GET /api/v1/references?to=dispatch://<KEY>`: on production with this pod's token (read
 * from the file `DISPATCH_TOKEN_FILE` names, sent only to `DISPATCH_URL`, and never printed),
 * and on the preview as the person `--login` names, signed in by the preview's development
 * sign-in. Production is only read.
 *
 * Where the preview holds fewer links of a kind and project, it writes the missing ones through
 * the preview's API, as a person writes them, never by SQL: production's sources the preview
 * lacks first (a source of the issue's own conversation or documents, or one the preview's answer
 * names, is taken to be one the preview's copy holds, and comes last), newest first, each with
 * production's number of links of each kind, until the preview's count is production's; and it
 * writes them in production's order of `created_at`, oldest first, so the newest source is the
 * newest on the preview too. A document's block is a paragraph of a document, a comment's or a
 * message's block a paragraph of it, an ask's part its question or an option (eight at most, so
 * a source of more parts is more than one ask), each naming `dispatch://<KEY>`; an attached
 * document is a document of the issue itself, a child issue an issue with the issue as its
 * parent, and a blocker an issue blocked by it. A source of the issue's own is written on the
 * issue, any other on an issue of its own project the seeder makes for the purpose ("Links into
 * <KEY>, seeded by preview-links-seed.ts"), making the project where the preview lacks it. A link
 * of any other kind is not written, and the result names it.
 *
 * Then it reads the preview's counts again, every 10 s until each is at least production's or
 * `--settle` seconds (600) have passed, since the preview indexes what a write holds after it
 * answers, and prints one line `PREVIEW-LINKS-SEEDED <json>`: for each issue its counts on
 * production, and on the preview before and after, each count still short, each write it made
 * (the source it stands for, where, the item it made and its links) and each link it could not
 * write. It exits 0 when each count on the preview is at least production's, 1 otherwise, and 2
 * on a usage error. */
import { parseArgs } from "node:util";

import type { GraphEdge } from "../web/src/api/types";
import { edgesBySource } from "../web/src/features/refs/referenced-by-sources";
import { compareTimestamps } from "../web/src/lib/timestamps";
import { parseReferencesAnswer } from "./referenced-by-reading";

/** Links by source kind, then by source project. */
export type LinkCounts = Record<string, Record<string, number>>;

/** The kind of the block a link from a block of an ask, a comment or a message is. */
const ITEM_BLOCK_KINDS: Record<string, string> = {
  ask: "ask part",
  comment: "comment block",
  message: "message block",
};

/** The kind of source `edge` is a link from, as the seeder counts and writes it. */
function linkSourceKind(edge: GraphEdge): string {
  const { kind, node } = edge;
  if (kind === "attached_to" && node.kind === "artifact") return "attached document";
  if (kind === "child_of" && node.kind === "issue") return "child issue";
  if (kind === "blocked_by" && node.kind === "issue") return "blocker";
  if (kind === "mentions" && node.kind === "block") {
    if (node.document !== undefined) return "document block";
    const item = ITEM_BLOCK_KINDS[node.parent?.kind ?? ""];
    if (item !== undefined) return item;
  }
  return `${kind} from ${node.kind}`;
}

/** The project of the node `edge` is a link from. */
function linkProject(edge: GraphEdge): string {
  return edge.node.project ?? edge.node.issue_key?.split("-")[0] ?? "-";
}

/** How many of `edges` are of each source kind and project. */
export function linkCounts(edges: readonly GraphEdge[]): LinkCounts {
  const counts: LinkCounts = {};
  for (const edge of edges) {
    const kind = linkSourceKind(edge);
    const projects = counts[kind] ?? {};
    const project = linkProject(edge);
    projects[project] = (projects[project] ?? 0) + 1;
    counts[kind] = projects;
  }
  return counts;
}

/** One source of an issue's links, as the list draws it (`sourceKey`): its project, whether it is
 *  the issue's own (a comment, an ask, a message or a document of the issue), the time of its
 *  newest link, and its links of each source kind. */
export interface LinkSource {
  readonly key: string;
  readonly project: string;
  readonly own: boolean;
  readonly newest: string;
  readonly links: Record<string, number>;
}

/** The sources of `edges`, the links into the issue `issueKey`, in the order of their first
 *  link. */
export function linkSources(edges: readonly GraphEdge[], issueKey: string): LinkSource[] {
  return [...edgesBySource(edges)].map(([key, group]) => {
    const links: Record<string, number> = {};
    for (const edge of group.edges) {
      const kind = linkSourceKind(edge);
      links[kind] = (links[kind] ?? 0) + 1;
    }
    const [first, ...rest] = group.edges as [GraphEdge, ...GraphEdge[]];
    return {
      key,
      links,
      newest: rest.reduce(
        (newest, edge) =>
          compareTimestamps(edge.created_at, newest) > 0 ? edge.created_at : newest,
        first.created_at
      ),
      own: key.startsWith(`dispatch://${issueKey}/`),
      project: linkProject(first),
    };
  });
}

/** A source the seeder writes: production's source, and the links of each kind it writes of it
 *  (`links`), which are production's (`production`) unless the preview's count was nearer. */
export interface SeedEntry extends LinkSource {
  readonly production: Record<string, number>;
}

/** The sources to write so the preview's counts (`preview`) reach production's (`production`),
 *  in the order to write them, oldest first. Production's sources the preview lacks come first,
 *  newest first, and then those it is taken to hold (`own`, or a key `previewKeys` holds), each
 *  written with as many of its links of each kind as the preview still lacks of that kind and
 *  project. */
export function seedPlan(
  sources: readonly LinkSource[],
  production: LinkCounts,
  preview: LinkCounts,
  previewKeys: ReadonlySet<string>
): SeedEntry[] {
  const short = new Map<string, number>();
  for (const [kind, projects] of Object.entries(production)) {
    for (const [project, count] of Object.entries(projects)) {
      const lacking = count - (preview[kind]?.[project] ?? 0);
      if (lacking > 0) short.set(`${kind}\n${project}`, lacking);
    }
  }
  const newestFirst = (a: LinkSource, b: LinkSource) => compareTimestamps(b.newest, a.newest);
  const held = (source: LinkSource) => source.own || previewKeys.has(source.key);
  const candidates = [
    ...sources.filter((source) => !held(source)).sort(newestFirst),
    ...sources.filter(held).sort(newestFirst),
  ];
  const plan: SeedEntry[] = [];
  for (const source of candidates) {
    const links: Record<string, number> = {};
    for (const [kind, count] of Object.entries(source.links)) {
      const slot = `${kind}\n${source.project}`;
      const taken = Math.min(count, short.get(slot) ?? 0);
      if (taken === 0) continue;
      links[kind] = taken;
      short.set(slot, (short.get(slot) ?? 0) - taken);
    }
    if (Object.keys(links).length > 0) plan.push({ ...source, links, production: source.links });
  }
  return plan.sort((a, b) => compareTimestamps(a.newest, b.newest));
}

/** The kinds the seeder writes; a link of any other kind is named and not written. */
const WRITTEN_KINDS = new Set([
  "document block",
  "comment block",
  "message block",
  "ask part",
  "attached document",
  "child issue",
  "blocker",
]);

/** An ask's options at most (`maxAskOptions`), so an ask holds its question and as many parts. */
const ASK_OPTIONS = 8;

/** The paragraphs of one comment or message at most: each is about 40 characters, far under the
 *  server's 32,000 of a body. */
const BODY_PARAGRAPHS = 400;

/** Every count of `production` the preview's count (`after`) is below. */
function shortOf(production: LinkCounts, after: LinkCounts) {
  return Object.entries(production).flatMap(([kind, projects]) =>
    Object.entries(projects).flatMap(([project, count]) => {
      const held = after[kind]?.[project] ?? 0;
      return held < count ? [{ kind, preview: held, production: count, project }] : [];
    })
  );
}

class UsageError extends Error {}

/** A write or read the preview refused: its status and its error's code, never the rest of its
 *  answer, which can quote what was written. */
class Refused extends Error {}

const USAGE = `usage: DISPATCH_URL=... DISPATCH_TOKEN_FILE=... \\
       bun packages/dispatch/e2e/preview-links-seed.ts <preview address> <KEY>... --login <login> \\
       [--settle <seconds>]
  --login <login>      write and read the preview as the person its development sign-in signs in
  --settle <seconds>   how long to read the preview's counts again until each is production's
                       (default 600)`;

interface Options {
  readonly preview: URL;
  readonly keys: readonly string[];
  readonly login: string;
  readonly settleMs: number;
}

/** The flags and positionals of the command line, as `parseArgs` reads them; a refusal is a
 *  usage error. */
function readArgs(args: string[]) {
  try {
    return parseArgs({
      allowPositionals: true,
      args,
      options: {
        help: { short: "h", type: "boolean" },
        login: { type: "string" },
        settle: { type: "string" },
      },
      strict: true,
    });
  } catch (error) {
    throw new UsageError(error instanceof Error ? error.message : String(error));
  }
}

function parseOptions(argv: readonly string[]): Options | "help" {
  const { positionals, values } = readArgs([...argv]);
  if (values.help) return "help";
  const [address, ...keys] = positionals;
  if (address === undefined || keys.length === 0)
    throw new UsageError("name the preview and each issue");
  let preview: URL;
  try {
    preview = new URL(address);
  } catch {
    throw new UsageError(`${address} is no address`);
  }
  for (const key of keys) {
    if (!/^[A-Z][A-Z0-9]*-[1-9][0-9]*$/.test(key)) throw new UsageError(`${key} is no issue key`);
  }
  if (new Set(keys).size !== keys.length) throw new UsageError("name each issue once");
  if (values.login === undefined || values.login === "")
    throw new UsageError("--login is required");
  const settle = values.settle === undefined ? 600 : Number(values.settle);
  if (!Number.isInteger(settle) || settle < 0) {
    throw new UsageError(`--settle is a whole number of seconds, not ${values.settle}`);
  }
  return { keys, login: values.login, preview, settleMs: settle * 1000 };
}

/** Production, read with this pod's token, which goes to `DISPATCH_URL` alone. */
class Production {
  private constructor(
    private readonly base: URL,
    private readonly token: string
  ) {}

  static async open(preview: URL): Promise<Production> {
    const address = process.env.DISPATCH_URL ?? "";
    const tokenFile = process.env.DISPATCH_TOKEN_FILE ?? "";
    if (address === "" || tokenFile === "")
      throw new UsageError("set DISPATCH_URL and DISPATCH_TOKEN_FILE");
    const base = new URL(address);
    if (base.origin === preview.origin)
      throw new UsageError(
        "the preview address is production's: the seeder writes to a preview only"
      );
    return new Production(base, (await Bun.file(tokenFile).text()).trim());
  }

  async references(key: string): Promise<GraphEdge[]> {
    const url = new URL(
      `/api/v1/references?${new URLSearchParams({ to: `dispatch://${key}` })}`,
      this.base
    );
    const response = await fetch(url, { headers: { Authorization: `Bearer ${this.token}` } });
    if (!response.ok)
      throw new Error(`production's GET /api/v1/references of ${key} answered ${response.status}`);
    return parseReferencesAnswer(await response.json());
  }
}

/** The preview, read and written as one person. */
class Preview {
  private constructor(
    readonly base: URL,
    private readonly cookie: string
  ) {}

  static async signIn(base: URL, login: string): Promise<Preview> {
    const url = new URL("/auth/_dev/signin", base);
    url.searchParams.set("login", login);
    url.searchParams.set("next", "/");
    const response = await fetch(url, { redirect: "manual" });
    const cookie = response.headers
      .getSetCookie()
      .map((line) => line.split(";")[0] ?? "")
      .find((pair) => pair.startsWith("dsession="));
    if (response.status !== 302 || cookie === undefined) {
      throw new Error(`the preview's development sign-in of ${login} answered ${response.status}`);
    }
    return new Preview(base, cookie);
  }

  async send(method: string, path: string, body?: object): Promise<unknown> {
    const response = await fetch(new URL(`/api/v1/${path}`, this.base), {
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
      const code = /"code"\s*:\s*"([A-Z_]+)"/.exec(text)?.[1] ?? "";
      throw new Refused(
        `${method} /api/v1/${path.split("?")[0]}: ${response.status} ${code}`.trimEnd()
      );
    }
    return text === "" ? undefined : JSON.parse(text);
  }

  async references(key: string): Promise<GraphEdge[]> {
    return parseReferencesAnswer(
      await this.send("GET", `references?${new URLSearchParams({ to: `dispatch://${key}` })}`)
    );
  }
}

/** The `id` a create of a comment, a message or an ask answered with. */
function createdId(answer: unknown): string {
  if (
    typeof answer === "object" &&
    answer !== null &&
    "id" in answer &&
    typeof answer.id === "string"
  ) {
    return answer.id;
  }
  throw new Error("the create's answer names no id");
}

/** The `key` a create of an issue answered with. */
function createdKey(answer: unknown): string {
  if (
    typeof answer === "object" &&
    answer !== null &&
    "key" in answer &&
    typeof answer.key === "string"
  ) {
    return answer.key;
  }
  throw new Error("the create's answer names no key");
}

/** The slug of the document an upload answered with (`{artifact, version}`). */
function createdSlug(answer: unknown): string {
  const artifact =
    typeof answer === "object" && answer !== null && "artifact" in answer
      ? answer.artifact
      : undefined;
  if (
    typeof artifact === "object" &&
    artifact !== null &&
    "slug" in artifact &&
    typeof artifact.slug === "string"
  ) {
    return artifact.slug;
  }
  throw new Error("the upload's answer names no document");
}

/** `count` paragraphs, each naming the issue `key`. */
function linkParagraphs(key: string, count: number, from = 0): string[] {
  return Array.from({ length: count }, (_, index) => `Link ${from + index + 1}: dispatch://${key}`);
}

/** One write the seeder made: the source it stands for, the issue it was made on, the item it
 *  made (an id, a document's slug or an issue's key) and the links it holds. */
interface Written {
  readonly source: string;
  readonly on: string;
  readonly item: string;
  readonly links: Record<string, number>;
}

/** What the seeder wrote, or could not, into one issue's links. */
interface Seeding {
  readonly written: Written[];
  readonly unwritten: { source: string; kind: string; links: number }[];
  readonly refusals: { source: string; error: string }[];
}

/** Writes each source of `plan` into the preview, as links into the issue `key`. */
async function writePlan(
  preview: Preview,
  key: string,
  plan: readonly SeedEntry[],
  run: string
): Promise<Seeding> {
  const seeding: Seeding = { refusals: [], unwritten: [], written: [] };
  const projects = new Set<string>();
  const seedIssues = new Map<string, string>();
  let documents = 0;
  const projectOf = async (project: string) => {
    if (projects.has(project)) return;
    const answer = await preview.send("GET", "projects");
    const list = Array.isArray(answer) ? answer : madeList(answer);
    if (
      !list.some(
        (row) => typeof row === "object" && row !== null && "key" in row && row.key === project
      )
    ) {
      await preview.send("POST", "projects", { key: project, name: project });
    }
    projects.add(project);
  };
  /** The issue a source that is not the issue's own is written on: one per project. */
  const seedIssue = async (project: string) => {
    const held = seedIssues.get(project);
    if (held !== undefined) return held;
    await projectOf(project);
    const made = createdKey(
      await preview.send("POST", "issues", {
        force: true,
        project,
        title: `Links into ${key}, seeded by preview-links-seed.ts`,
      })
    );
    seedIssues.set(project, made);
    return made;
  };
  const document = async (on: string, blocks: number) => {
    documents += 1;
    const content =
      blocks === 0
        ? "A document seeded by preview-links-seed.ts."
        : linkParagraphs(key, blocks).join("\n\n");
    const answer = await preview.send("POST", `issues/${on}/artifacts`, {
      content,
      name: `seeded-links-${run}-${documents}.md`,
    });
    return createdSlug(answer);
  };
  for (const entry of plan) {
    const note = (on: string, item: string, links: Record<string, number>) => {
      seeding.written.push({ item, links, on, source: entry.key });
      console.log(JSON.stringify({ item, key, links, on, source: entry.key, step: "wrote" }));
    };
    try {
      const { links } = entry;
      // The issue a source of the issue's own is written on, and any other source's.
      const on = async () => (entry.own ? key : await seedIssue(entry.project));
      for (const [kind, count] of Object.entries(links)) {
        if (!WRITTEN_KINDS.has(kind))
          seeding.unwritten.push({ kind, links: count, source: entry.key });
      }
      const attached = links["attached document"] ?? 0;
      const blocks = links["document block"] ?? 0;
      if (attached > 0) {
        // An attached document is the issue's own, and holds the source's blocks that cite it.
        for (let index = 0; index < attached; index++) {
          const held = index === 0 ? blocks : 0;
          note(key, await document(key, held), {
            "attached document": 1,
            ...(held > 0 ? { "document block": held } : {}),
          });
        }
      } else if (blocks > 0) {
        const where = await on();
        note(where, await document(where, blocks), { "document block": blocks });
      }
      for (const [kind, path] of [
        ["comment block", "comments"],
        ["message block", "messages"],
      ] as const) {
        const count = links[kind] ?? 0;
        for (let from = 0; from < count; from += BODY_PARAGRAPHS) {
          const paragraphs = linkParagraphs(key, Math.min(BODY_PARAGRAPHS, count - from), from);
          const where = await on();
          const answer = await preview.send("POST", `issues/${where}/${path}`, {
            body: paragraphs.join("\n\n"),
          });
          note(where, createdId(answer), { [kind]: paragraphs.length });
        }
      }
      const parts = links["ask part"] ?? 0;
      for (let from = 0; from < parts; from += ASK_OPTIONS + 1) {
        const [question, ...options] = linkParagraphs(
          key,
          Math.min(ASK_OPTIONS + 1, parts - from),
          from
        ) as [string, ...string[]];
        const where = await on();
        const answer = await preview.send("POST", `issues/${where}/asks`, {
          options: options.map((label) => ({ label })),
          question: `Seeded question. ${question}`,
        });
        note(where, createdId(answer), { "ask part": options.length + 1 });
      }
      for (let index = 0; index < (links["child issue"] ?? 0); index++) {
        await projectOf(entry.project);
        const answer = await preview.send("POST", "issues", {
          force: true,
          parent: key,
          project: entry.project,
          title: `A child of ${key}, seeded by preview-links-seed.ts`,
        });
        note(entry.project, createdKey(answer), { "child issue": 1 });
      }
      for (let index = 0; index < (links.blocker ?? 0); index++) {
        await projectOf(entry.project);
        const answer = await preview.send("POST", "issues", {
          blocked_by: [key],
          force: true,
          project: entry.project,
          title: `Blocked by ${key}, seeded by preview-links-seed.ts`,
        });
        note(entry.project, createdKey(answer), { blocker: 1 });
      }
    } catch (error) {
      if (!(error instanceof Refused)) throw error;
      seeding.refusals.push({ error: error.message, source: entry.key });
      console.log(
        JSON.stringify({ error: error.message, key, source: entry.key, step: "refused" })
      );
    }
  }
  return seeding;
}

/** The list a `GET /api/v1/projects` answer that is no bare list holds in `projects`. */
function madeList(answer: unknown): unknown[] {
  const list =
    typeof answer === "object" && answer !== null && "projects" in answer
      ? answer.projects
      : undefined;
  if (!Array.isArray(list)) throw new Error("the preview's project list holds no projects");
  return list;
}

async function main(argv: readonly string[]): Promise<number> {
  let options: Options;
  let production: Production;
  let preview: Preview;
  try {
    const parsed = parseOptions(argv);
    if (parsed === "help") {
      console.log(USAGE);
      return 0;
    }
    options = parsed;
    production = await Production.open(options.preview);
    preview = await Preview.signIn(options.preview, options.login);
  } catch (error) {
    if (error instanceof UsageError) {
      console.error(`preview-links-seed: ${error.message}\n${USAGE}`);
      return 2;
    }
    console.error(`preview-links-seed: ${error instanceof Error ? error.message : String(error)}`);
    return 1;
  }
  const started = Date.now();
  const run = new Date()
    .toISOString()
    .replace(/[-:]/g, "")
    .replace(/\.[0-9]+Z$/, "Z");
  const issues: Record<string, { production: LinkCounts; before: LinkCounts; seeding: Seeding }> =
    {};
  for (const key of options.keys) {
    const productionEdges = await production.references(key);
    const productionCounts = linkCounts(productionEdges);
    const sources = linkSources(productionEdges, key);
    const previewEdges = await preview.references(key);
    const before = linkCounts(previewEdges);
    const previewKeys = new Set(linkSources(previewEdges, key).map((source) => source.key));
    const plan = seedPlan(sources, productionCounts, before, previewKeys);
    console.log(
      JSON.stringify({
        key,
        short: shortOf(productionCounts, before),
        sources: plan.length,
        step: "plan",
      })
    );
    issues[key] = {
      before,
      production: productionCounts,
      seeding: await writePlan(preview, key, plan, run),
    };
  }
  // The preview indexes a document's, a comment's, a message's and an ask's links after the
  // write answers, so the counts are read again until each is production's or the time is up.
  const deadline = Date.now() + options.settleMs;
  const after: Record<string, LinkCounts> = {};
  for (;;) {
    for (const key of options.keys) after[key] = linkCounts(await preview.references(key));
    const short = options.keys.flatMap((key) =>
      shortOf(issues[key]?.production ?? {}, after[key] ?? {})
    );
    console.log(JSON.stringify({ short: short.length, step: "counts" }));
    if (short.length === 0 || Date.now() >= deadline) break;
    await Bun.sleep(Math.min(10_000, Math.max(0, deadline - Date.now())));
  }
  let reached = true;
  const report: Record<string, unknown> = {};
  for (const key of options.keys) {
    const issue = issues[key];
    if (issue === undefined) continue;
    const short = shortOf(issue.production, after[key] ?? {});
    if (short.length > 0) reached = false;
    report[key] = {
      after: after[key] ?? {},
      before: issue.before,
      production: issue.production,
      refusals: issue.seeding.refusals,
      short,
      unwritten: issue.seeding.unwritten,
      written: issue.seeding.written,
    };
  }
  console.log(
    `PREVIEW-LINKS-SEEDED ${JSON.stringify({
      issues: report,
      keys: options.keys,
      reached,
      seconds: Math.round((Date.now() - started) / 1000),
      target: options.preview.origin,
    })}`
  );
  return reached ? 0 : 1;
}

// The test imports the grouping from this file: the command line runs only when bun runs the
// script itself.
if (import.meta.main) {
  process.exit(await main(Bun.argv.slice(2)));
}
