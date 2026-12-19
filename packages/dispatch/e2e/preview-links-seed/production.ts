/** The seeder's read of production: the links into a production issue, counted by source kind and
 *  source project and grouped into the sources the list draws, and the reads themselves, sent with
 *  this pod's own credential through `dispatch api`. */
import type { GraphEdge } from "../../web/src/api/types";
import { type BlockItemKind, isBlockItemKind } from "../../web/src/features/refs/block-reference";
import { edgesBySource } from "../../web/src/features/refs/referenced-by-sources";
import { compareTimestamps } from "../../web/src/lib/timestamps";
import { parseReferencesAnswer, sourceProject } from "../referenced-by-reading";
import { UsageError } from "./usage-error";

/** Links by source kind, then by source project. */
export type LinkCounts = Record<string, Record<string, number>>;

/** The kind of the block a link from a block of an ask, a comment or a message is. */
const ITEM_BLOCK_KINDS: Record<BlockItemKind, string> = {
  ask: "ask part",
  comment: "comment block",
  message: "message block",
};

/** The kind of source `edge` is a link from, as the seeder counts and writes it. */
export function linkSourceKind(edge: GraphEdge): string {
  const { kind, node } = edge;
  if (kind === "attached_to" && node.kind === "artifact") return "attached document";
  if (kind === "child_of" && node.kind === "issue") return "child issue";
  if (kind === "blocked_by" && node.kind === "issue") return "blocker";
  if (kind === "mentions" && node.kind === "block") {
    if (node.document !== undefined) return "document block";
    if (isBlockItemKind(node.parent?.kind)) return ITEM_BLOCK_KINDS[node.parent.kind];
  }
  return `${kind} from ${node.kind}`;
}

/** How many of `edges` are of each source kind and project. */
export function linkCounts(edges: readonly GraphEdge[]): LinkCounts {
  const counts: LinkCounts = {};
  for (const edge of edges) {
    const kind = linkSourceKind(edge);
    const projects = counts[kind] ?? {};
    const project = sourceProject(edge);
    projects[project] = (projects[project] ?? 0) + 1;
    counts[kind] = projects;
  }
  return counts;
}

/** One source of an issue's links, as the list draws it (`sourceKey`): its project, whether it is
 *  the issue's own (a comment, an ask, a message or a document of the issue), the time of its
 *  newest link, its links of each source kind, and the document it is, where it is one. */
export interface LinkSource {
  readonly key: string;
  readonly project: string;
  readonly own: boolean;
  readonly newest: string;
  readonly links: Record<string, number>;
  readonly document: string | undefined;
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
    const document = group.edges
      .map((edge) =>
        edge.node.kind === "artifact"
          ? edge.node.id
          : edge.node.parent?.kind === "artifact"
            ? edge.node.parent.id
            : undefined
      )
      .find((id) => id !== undefined);
    return {
      document,
      key,
      links,
      newest: rest.reduce(
        (newest, edge) =>
          compareTimestamps(edge.created_at, newest) > 0 ? edge.created_at : newest,
        first.created_at
      ),
      own: key.startsWith(`dispatch://${issueKey}/`),
      project: sourceProject(first),
    };
  });
}

/** How long the seeder waits out the secrets broker, at most, across one read of production. */
const RATE_LIMIT_WAIT_MS = 300_000;

/** The answer of `send`, sent again while the secrets broker refuses this pod's token trade for
 *  its rate (`RATE_LIMITED`) or cannot be reached (`BROKER_UNAVAILABLE`), after the wait the
 *  refusal names (`trading again in <n> s`, or `try again in a minute`, else 10 s), until
 *  `RATE_LIMIT_WAIT_MS` have been waited: each `dispatch api` trades a token, every role of the
 *  pod trades with the same machine token, and the seeder reads production once for each source
 *  document. Any other refusal is answered at once. */
export async function throughRateLimit(
  send: () => Promise<{ body: unknown } | { refusal: string }>,
  sleep: (ms: number) => Promise<void> = Bun.sleep
): Promise<{ body: unknown } | { refusal: string }> {
  let waited = 0;
  for (;;) {
    const answer = await send();
    if (!("refusal" in answer)) return answer;
    const { refusal } = answer;
    if (!refusal.includes("RATE_LIMITED") && !refusal.includes("BROKER_UNAVAILABLE")) return answer;
    if (waited >= RATE_LIMIT_WAIT_MS) return answer;
    const seconds = /trading again in (\d+) s/.exec(refusal)?.[1];
    const wait =
      seconds !== undefined
        ? Number(seconds) * 1000
        : refusal.includes("try again in a minute")
          ? 60_000
          : 10_000;
    await sleep(wait);
    waited += wait;
  }
}

/** Production, read with this pod's own credential through the `dispatch` command (`dispatch api`),
 *  which signs each request as the session the pod runs: a bare bearer token of that credential
 *  answers nothing, since the broker binds it to a key that signs each request. */
export class Production {
  private constructor() {}

  static async open(preview: URL): Promise<Production> {
    const address = process.env.DISPATCH_URL ?? "";
    if (address === "") throw new UsageError("set DISPATCH_URL, as the dispatch command reads it");
    if (new URL(address).origin === preview.origin)
      throw new UsageError(
        "the preview address is production's: the seeder writes to a preview only"
      );
    return new Production();
  }

  /** The answer of `path`, or the refusal's code and words where `dispatch api` refused it. */
  private send(path: string): Promise<{ body: unknown } | { refusal: string }> {
    return throughRateLimit(async () => {
      const run = Bun.spawn(["dispatch", "api", "--path", path], {
        stderr: "pipe",
        stdout: "pipe",
      });
      const [body, errors, exit] = await Promise.all([
        new Response(run.stdout).text(),
        new Response(run.stderr).text(),
        run.exited,
      ]);
      if (exit !== 0) return { refusal: (errors.trim() || body.trim()).split("\n")[0] ?? "" };
      return { body: JSON.parse(body) };
    });
  }

  private async read(path: string, what: string): Promise<unknown> {
    const answer = await this.send(path);
    if ("refusal" in answer)
      throw new Error(`production's read of ${what} failed: ${answer.refusal}`);
    return answer.body;
  }

  async references(key: string, position: number): Promise<GraphEdge[]> {
    return parseReferencesAnswer(
      await this.read(
        `/api/v1/references?${new URLSearchParams({ to: `dispatch://${key}` })}`,
        `the links into key ${position + 1}`
      )
    );
  }

  /** Each document's count of blocks, read once: the spec of an issue is asked for before its
   *  stand-in is made and again with the issue's other source documents. */
  private readonly blockCounts = new Map<string, number | null>();

  /** How many blocks the document `id` holds: 0 for a file or a picture (`NOT_DOCUMENT`), which
   *  holds none, and null where production refuses this pod the document (`ARTIFACT_NOT_FOUND`: a
   *  document of a project its credential does not read, whose blocks still link the issue in the
   *  whole read), whose stand-in then holds its linking blocks alone. */
  async blocks(id: string): Promise<number | null> {
    const held = this.blockCounts.get(id);
    if (held !== undefined) return held;
    const answer = await this.send(`/api/v1/artifacts/${id}/blocks`);
    let count: number | null;
    if (!("refusal" in answer)) {
      count = Array.isArray(answer.body) ? answer.body.length : 0;
    } else if (answer.refusal.startsWith("NOT_DOCUMENT")) {
      count = 0;
    } else if (answer.refusal.startsWith("ARTIFACT_NOT_FOUND")) {
      this.unreadDocuments += 1;
      count = null;
    } else {
      throw new Error(`production's read of a source document's blocks failed: ${answer.refusal}`);
    }
    this.blockCounts.set(id, count);
    return count;
  }

  /** How many source documents production refused this pod (`blocks`). */
  unreadDocuments = 0;
}
