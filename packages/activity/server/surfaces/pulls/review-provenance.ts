import type { Database } from "bun:sqlite";
import { z } from "zod";
import { timestampSchema } from "../../../shared/contract";
import { pullRepoSchema, reviewedCommitSchema } from "./contract";
import { pullKey, type Unit } from "./units";

type ReviewKey = { repo: string; number: number; reviewId: string };
type Observation = { reviewedCommit: string; submittedAt: string; observedAt: number };
type SavedObservation = ReviewKey & Observation;
export type ReviewReader = (key: ReviewKey, signal: AbortSignal) => Promise<Observation | null>;

type GitHubRequest = (url: string, options: RequestInit) => Promise<Response>;
const github = "https://api.github.com";
const reviewId = /^[1-9]\d*$/;
const responseSchema = z.object({
  id: z.int().positive(),
  pull_request_url: z.string(),
  commit_id: reviewedCommitSchema,
  submitted_at: timestampSchema,
});

export function githubReviewReader(
  token: () => Promise<string>,
  request: GitHubRequest = fetch,
  now = Date.now
): ReviewReader {
  return async ({ repo, number, reviewId: id }, signal) => {
    if (
      !pullRepoSchema.safeParse(repo).success ||
      /\/\.{1,2}$/.test(repo) ||
      !Number.isSafeInteger(number) ||
      number < 1 ||
      !reviewId.test(id)
    ) {
      return null;
    }
    signal.throwIfAborted();
    const secret = await token();
    if (!secret) return null;
    const pull = `${github}/repos/${repo}/pulls/${number}`;
    const response = await request(`${pull}/reviews/${id}`, {
      headers: {
        Accept: "application/vnd.github+json",
        Authorization: `Bearer ${secret}`,
        "X-GitHub-Api-Version": "2022-11-28",
      },
      redirect: "error",
      signal,
    });
    if (!response.ok) {
      await response.body?.cancel();
      return null;
    }
    const { success, data } = responseSchema.safeParse(await response.json());
    if (
      !success ||
      String(data.id) !== id ||
      data.pull_request_url.toLowerCase() !== pull.toLowerCase()
    ) {
      return null;
    }
    return { reviewedCommit: data.commit_id, submittedAt: data.submitted_at, observedAt: now() };
  };
}

export function reviewIdOf({ kind, id }: { kind: string; id: string }) {
  if (kind !== "review" && kind !== "decision") return undefined;
  if (!id.startsWith(`${kind}:`)) return undefined;
  const value = id.slice(kind.length + 1);
  return reviewId.test(value) ? value : undefined;
}

const maxReviewsPerPart = 16;
const parallelReviews = 4;
const maxReviewReadMs = 1_000;

export async function observeReviews(
  db: Database,
  units: readonly Unit[],
  loaded: ReadonlySet<string>,
  read: ReviewReader | undefined,
  remainingMs: number,
  signal: AbortSignal
): Promise<SavedObservation[]> {
  if (!read || remainingMs < 1 || signal.aborted) return [];
  const candidates = new Map<string, { key: ReviewKey; received: number }>();
  for (const unit of units) {
    const id = reviewIdOf(unit);
    if (id === undefined) continue;
    const { repo, number, received } = unit;
    const pull = pullKey(repo, number);
    if (!loaded.has(pull)) continue;
    const key = `${pull}:${id}`;
    const prior = candidates.get(key);
    if (!prior || received > prior.received)
      candidates.set(key, { key: { repo, number, reviewId: id }, received });
  }
  if (candidates.size === 0) return [];
  const saved = db.query<{ known: number }, [string, number, string]>(
    "SELECT 1 AS known FROM pulls_review_rest WHERE repo = ? AND number = ? AND review_id = ?"
  );
  const pending = [...candidates.values()].sort((a, b) => b.received - a.received).values();
  const found: SavedObservation[] = [];
  const deadline = AbortSignal.any([
    signal,
    AbortSignal.timeout(Math.min(maxReviewReadMs, Math.floor(remainingMs))),
  ]);
  let attempts = 0;
  await Promise.all(
    Array.from({ length: parallelReviews }, async () => {
      for (const { key } of pending) {
        if (deadline.aborted || attempts >= maxReviewsPerPart) break;
        if (saved.get(key.repo, key.number, key.reviewId)) continue;
        attempts++;
        const answer = await read(key, deadline).catch(() => null);
        if (answer && !deadline.aborted) found.push({ ...key, ...answer });
      }
    })
  );
  return found;
}

export function saveReviewObservations(db: Database, observations: readonly SavedObservation[]) {
  if (observations.length === 0) return;
  const insert = db.query(`INSERT INTO pulls_review_rest
    (repo, number, review_id, reviewed_commit, submitted_at, observed_at)
    VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (repo, number, review_id) DO NOTHING`);
  for (const { repo, number, reviewId, reviewedCommit, submittedAt, observedAt } of observations)
    insert.run(repo, number, reviewId, reviewedCommit, submittedAt, observedAt);
}

export function reviewObservationAt(db: Database, key: ReviewKey, observed: number) {
  return db
    .query<Observation, [string, number, string, number]>(
      `SELECT reviewed_commit AS reviewedCommit, submitted_at AS submittedAt, observed_at AS observedAt
      FROM pulls_review_rest WHERE repo = ? AND number = ? AND review_id = ? AND observed_at <= ?`
    )
    .get(key.repo, key.number, key.reviewId, observed);
}
