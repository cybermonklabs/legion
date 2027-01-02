/**
 * The text of an issue's Dispatch comments, in the form the history's finders need: the pull
 * requests each names, the Dispatch records it links to, and its first sentence. It reads
 * `GET /api/v1/issues/{key}/comments`, which lists every comment of the issue in one answer, each
 * with its body, author and time; the list has no pages.
 */
import { z } from "zod";
import { dispatchLink } from "../overview/checkin/links";
import type { Ref } from "./partition";

export type CommentText = {
  id: string;
  issue: string;
  at: number;
  /** The author: a person's login, an agent session's id, or a Dispatch service's name. */
  by: string;
  /** The author's kind as Dispatch records it: `user` (a person), `session` (an agent) or `system`. */
  byKind: string;
  ref: Ref;
  /**
   * The pull requests the body names, as `owner/repo#n`, each once in the order of first mention.
   * It takes a GitHub pull request URL and `owner/repo#n` always; `#n` when the issue's own
   * repository is known; and `name#n` when `name` is that repository's name or the name of one
   * other known repository. A GitHub issue URL names no pull request.
   */
  pulls: string[];
  /**
   * The Dispatch records the body links to, as `KEY/comment/id`, `KEY/ask/id` or
   * `KEY/artifact/slug`, each once in the order of first mention. It takes `dispatch://` links and
   * Dispatch web links (`/issues/KEY/comments/id`, `/asks/id`, `/artifacts/slug`), without their
   * version or anchor; a link to an issue's spec (`dispatch://KEY/spec`) is its document
   * `KEY/artifact/spec`.
   */
  cites: string[];
  /** The body's first sentence, markdown stripped, at most 200 characters. */
  words: string;
};

export type CommentReadOptions = {
  signal?: AbortSignal;
  /** The Dispatch web origin the comments' links use; without one they link as `dispatch://`. */
  origin?: string;
  /** The issue's own repository, `owner/repo` (Dispatch's `resolved_repo`): `#n` names its pull request n. */
  repository?: string | null;
  /** Other repositories, `owner/repo`: `name#n` names pull request n of the one called `name`. */
  repositories?: readonly string[];
};

const time = z.string().refine((value) => Number.isFinite(Date.parse(value)), "not a time");
const commentsIn = z.array(
  z.object({
    id: z.string().min(1),
    issue_key: z.string().optional(),
    author: z.object({ kind: z.string(), id: z.string() }),
    body: z.string().nullable().optional(),
    created_at: time,
    deleted_at: z.string().nullable().optional(),
  })
);

/** Reads the comments of issue `key`; a read that fails, or a reply not of this form, is an error. */
export async function readCommentTexts(
  get: (path: string) => Promise<unknown>,
  key: string,
  options: CommentReadOptions = {}
): Promise<{ texts: CommentText[] } | { error: string }> {
  const { signal, origin } = options;
  signal?.throwIfAborted();
  let list: z.infer<typeof commentsIn>;
  try {
    const answer = await get(`/api/v1/issues/${encodeURIComponent(key)}/comments`);
    signal?.throwIfAborted();
    const parsed = commentsIn.safeParse(answer);
    if (!parsed.success) {
      const issue = parsed.error.issues[0];
      const where = issue?.path.length ? `${issue.path.join(".")}: ` : "";
      throw new Error(`the reply is not a comment list (${where}${issue?.message ?? "malformed"})`);
    }
    list = parsed.data;
  } catch (error) {
    signal?.throwIfAborted();
    const message = error instanceof Error ? error.message.split("\n")[0] : String(error);
    return { error: `Dispatch did not return the comments of ${key}: ${message}` };
  }
  const known = repositoryNames(options.repository ?? null, options.repositories ?? []);
  const texts = list
    // A deleted comment keeps no text.
    .filter((comment) => !comment.deleted_at)
    .map((comment): CommentText => {
      const issue = comment.issue_key || key;
      const body = comment.body ?? "";
      return {
        id: comment.id,
        issue,
        at: Date.parse(comment.created_at),
        by: comment.author.id,
        byKind: comment.author.kind,
        ref: {
          label: `${issue} comment`,
          href: dispatchLink(origin, issue, "comment", comment.id),
        },
        pulls: pullsOf(body, options.repository ?? null, known),
        cites: citesOf(body),
        words: wordsOf(body),
      };
    });
  return { texts: texts.sort((a, b) => a.at - b.at || a.id.localeCompare(b.id)) };
}

/** Each known repository by its name in lower case; a name two owners share names neither. */
function repositoryNames(own: string | null, others: readonly string[]) {
  const names = new Map<string, string | null>();
  for (const full of [own, ...others]) {
    const name = full?.split("/")[1]?.toLowerCase();
    if (!full || !name) continue;
    const held = names.get(name);
    names.set(name, held === undefined || held?.toLowerCase() === full.toLowerCase() ? full : null);
  }
  return names;
}

/** The matches of each pattern, in the order they stand in the text, each value once. */
function inOrder(found: { index: number; value: string }[]) {
  const seen = new Set<string>();
  const values: string[] = [];
  for (const { value } of found.sort((a, b) => a.index - b.index)) {
    const key = value.toLowerCase();
    if (seen.has(key)) continue;
    seen.add(key);
    values.push(value);
  }
  return values;
}

/** Spaces in place of a match, so the matches of later patterns keep their place in the body. */
const blank = (match: string) => " ".repeat(match.length);
const pullUrl = /https?:\/\/github\.com\/([\w.-]+)\/([\w.-]+)\/pull\/(\d+)/g;

function pullsOf(body: string, own: string | null, known: Map<string, string | null>) {
  const found: { index: number; value: string }[] = [];
  for (const match of body.matchAll(pullUrl))
    found.push({ index: match.index, value: `${match[1]}/${match[2]}#${match[3]}` });
  // The text forms are read outside links, and outside the label of a link to a pull request,
  // whose `#n` may name another repository than the issue's.
  const text = body
    .replace(/\[([^\]]*)\]\(https?:\/\/github\.com\/[^)\s]+\/pull\/\d+[^)\s]*\)/g, blank)
    .replace(/https?:\/\/\S+/g, blank);
  for (const match of text.matchAll(/(?<![\w./-])([\w.-]+)\/([\w.-]+)#(\d+)(?![\w-])/g))
    found.push({ index: match.index, value: `${match[1]}/${match[2]}#${match[3]}` });
  for (const match of text.matchAll(/(?<![\w./&#-])([\w.-]+)#(\d+)(?![\w-])/g)) {
    const full = known.get((match[1] as string).toLowerCase());
    if (full) found.push({ index: match.index, value: `${full}#${match[2]}` });
  }
  if (own)
    for (const match of text.matchAll(/(?<![\w&#])#(\d+)(?![\w-])/g))
      found.push({ index: match.index, value: `${own}#${match[1]}` });
  return inOrder(found);
}

/** An issue's key, or a project's key for a project's document. */
const ownerKey = "[A-Z][A-Z0-9]*(?:-\\d+)?";
const issueKey = "[A-Z][A-Z0-9]*-\\d+";
/** A record's id or slug ends at a space, a bracket, a quote, a version, an anchor or a path. */
const id = "[^\\s()\\[\\]<>\"'`#@,;?*|/]+";
const dispatchRecord = new RegExp(`dispatch://(${ownerKey})/(comment|ask|artifact)/(${id})`, "g");
const dispatchSpec = new RegExp(`dispatch://(${issueKey})/spec(?![\\w-])`, "g");
const webRecord = new RegExp(
  `https?://[\\w.-]+(?::\\d+)?/issues/(${issueKey})/(comments|asks|artifacts)/(${id})`,
  "g"
);
const webSpec = new RegExp(`https?://[\\w.-]+(?::\\d+)?/issues/(${issueKey})/spec(?![\\w-])`, "g");

function decoded(value: string) {
  try {
    return decodeURIComponent(value);
  } catch {
    return value;
  }
}

function citesOf(body: string) {
  const found: { index: number; value: string }[] = [];
  const add = (index: number, issue: string, kind: string, value: string) => {
    // A sentence's closing mark is not part of the id.
    const trimmed = decoded(value.replace(/[.:!]+$/, ""));
    if (trimmed) found.push({ index, value: `${issue}/${kind}/${trimmed}` });
  };
  for (const match of body.matchAll(dispatchRecord))
    add(match.index, match[1] as string, match[2] as string, match[3] as string);
  for (const match of body.matchAll(webRecord))
    add(match.index, match[1] as string, (match[2] as string).slice(0, -1), match[3] as string);
  for (const pattern of [dispatchSpec, webSpec])
    for (const match of body.matchAll(pattern))
      found.push({ index: match.index, value: `${match[1]}/artifact/spec` });
  return inOrder(found);
}

const listItem = /^\s*(?:[-*+]|\d+[.)])\s+/;
const heading = /^\s{0,3}#{1,6}\s+/;

/** Inline markdown as its text: links and images keep their words, marks go. */
function plain(value: string) {
  return value
    .replace(/!\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/<(https?:\/\/[^>\s]+)>/g, "$1")
    .replace(/<\/?[a-z][^>]*>/gi, " ")
    .replace(/`+([^`]*)`+/g, "$1")
    .replace(/(\*\*|__|~~)(.+?)\1/g, "$2")
    .replace(/(^|[^\w*])[*_](\S(?:.*?\S)?)[*_](?![\w*])/g, "$1$2")
    .replace(/\s+/g, " ")
    .trim();
}

function wordsOf(body: string) {
  const paragraphs = body
    .split(/\n\s*\n/)
    .map((paragraph) => paragraph.trim())
    .filter(Boolean);
  // A quote the comment opens with is someone else's words.
  const own = paragraphs.find((paragraph) => !paragraph.startsWith(">")) ?? paragraphs[0] ?? "";
  const lines = own.split("\n");
  const first = lines[0] ?? "";
  let unit: string;
  if (heading.test(first)) unit = first.replace(heading, "");
  else if (listItem.test(first)) unit = first.replace(listItem, "");
  else {
    // The paragraph's prose ends where a list or a heading starts.
    const end = lines.findIndex(
      (line, index) => index > 0 && (listItem.test(line) || heading.test(line))
    );
    unit = (end === -1 ? lines : lines.slice(0, end)).join(" ");
  }
  const words = plain(unit.replace(/^>\s?/gm, ""));
  const sentence = /[.!?]["')\]]*(?=\s|$)/.exec(words);
  const opening = sentence ? words.slice(0, sentence.index + sentence[0].length) : words;
  if (opening.length <= 200) return opening;
  const cut = opening.lastIndexOf(" ", 199);
  return `${opening.slice(0, cut > 0 ? cut : 199).trimEnd()}…`;
}
