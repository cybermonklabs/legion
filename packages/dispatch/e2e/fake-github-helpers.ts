import { type BrowserContext, test } from "@playwright/test";

import type {
  FakeGithubUser,
  IdentityArrival,
  OAuthSeed,
  RepositoryArrival,
} from "./fake-github-oauth";
import { harnessPorts } from "./harness-ports";

interface FakeGithubRepo {
  readonly contents: string;
  readonly actions?: string;
  readonly pull_requests?: string;
  readonly installation_id: number;
  readonly files?: Record<string, string>;
  readonly pulls?: Record<
    string,
    {
      head_sha: string;
      merged?: boolean;
      state: string;
      title: string;
      body?: string;
      head_ref?: string;
      head_repo?: string;
      base_ref?: string;
      updated_at?: string;
      merged_at?: string;
      merge_commit_sha?: string;
      author?: string;
      created_at?: string;
      labels?: readonly string[];
      messages?: readonly string[];
    }
  >;
  readonly check_runs?: Record<
    string,
    readonly {
      app_id?: number;
      check_suite_id: number;
      completed_at?: string | null;
      conclusion: string | null;
      html_url?: string;
      id: number;
      name: string;
      output?: { title: string | null; summary: string | null };
      status: string;
    }[]
  >;
  readonly check_run_faults?: Record<string, { status: number } | { hold_ms: number }>;
  readonly workflow_runs?: Record<
    string,
    readonly { check_suite_id: number; event: string; id: number; name: string }[]
  >;
  readonly default_branch?: string;
  readonly commit_pulls?: Record<string, readonly number[]>;
  readonly branch_commits?: Record<string, readonly string[]>;
  readonly commits?: readonly string[];
  readonly installation_missing?: boolean;
  readonly installation_events?: readonly string[];
  readonly branches?: readonly string[];
  readonly source_files?: Record<string, string>;
  readonly binary_files?: readonly string[];
  readonly visibility?: "PUBLIC" | "PRIVATE" | "INTERNAL" | "omit" | "null";
  readonly database_id?: number;
  readonly node_id?: string;
}

export type { FakeGithubRepo, FakeGithubUser };

/** Replaces the fake GitHub's installations wholesale: repositories present are
 * "App installed" with the given Contents permission; absent ones answer 404.
 * `files` (keyed by file name) populate .dispatch/architecture/, and the fake
 * derives the branch commit from their content, so a re-seed with different
 * files moves the commit exactly like a push. `pulls` (keyed by number), and
 * `check_runs` and `workflow_runs` (keyed by commit sha), answer the issue
 * header's GitHub link; `pulls` also answers GitHub's issues read of the same
 * number, which a reference card makes for a pull request's address, with its
 * `title` and `body`; `check_runs` also answers the results read of a check
 * CI proves, which takes a run's `completed_at`, `html_url` and `output` (each
 * answered as GitHub answers a run that has none when unset), and
 * `check_run_faults` (keyed by commit sha) makes that commit's check-runs read
 * answer `{status}` or wait `{hold_ms}` before answering. `commits` names the
 * commits the repository holds with nothing else attached to them, beside the
 * commits those fields imply: a result is refused `400 RESULT_COMMIT_UNKNOWN` at
 * any other 40-hex commit, so a row recording one names it here. A deployed server
 * (`PLAYWRIGHT_BASE_URL`) talks to no fake, so the test that seeds it there is
 * skipped at that point rather than failed. The skip is called only where it skips:
 * `test.skip` refuses a call outside a test even with a false condition, and the
 * stubbed rows' value test seeds the fake outside any (`e2e/stub/answers/values.ts`). */
export async function seedFakeGithub(repos: Record<string, FakeGithubRepo>): Promise<void> {
  if (process.env.PLAYWRIGHT_BASE_URL)
    test.skip(true, "the fake GitHub is unavailable with PLAYWRIGHT_BASE_URL");
  await putFakeGithubRepos(repos);
}

/** Reads the check_runs field from `GET /__fixture/requests`: check-runs reads since the last
 * seed, keyed by "owner/repo" and then by commit sha. The full answer is
 * `{check_runs: {"owner/repo": {"<sha>": <count>}}, paths: {"<pathname>": <count>}}`.
 * Each check-runs page is one read, faulted reads included; paths counts only non-fixture GETs.
 * Every seed (`seedFakeGithub`, `resetFakeGithub`) clears both counters.
 * Only a row that seeded the fake reads them. */
export async function fakeGithubCheckRunReads(): Promise<Record<string, Record<string, number>>> {
  const response = await fetch(
    `http://127.0.0.1:${harnessPorts().fakeGithub.port}/__fixture/requests`
  );
  if (!response.ok) {
    throw new Error(`read fake github requests: ${response.status}`);
  }
  const answer = (await response.json()) as {
    check_runs: Record<string, Record<string, number>>;
  };
  return answer.check_runs;
}

/** How many GraphQL reads the server sent the fake GitHub for the snippets of GitHub line links
 * since the last seed, keyed by "owner/repo" and then by blob (what a link names after `blob/`,
 * its ref and its path), from `GET /__fixture/requests`, whose answer holds them as
 * `{snippets: {"owner/repo": {"<blob>": <count>}}}`. A read forwarded to
 * `DISPATCH_E2E_GITHUB_READ_THROUGH_URL` is counted too, and every seed starts the counts again
 * from none. */
export async function fakeGithubSnippetReads(): Promise<Record<string, Record<string, number>>> {
  const response = await fetch(
    `http://127.0.0.1:${harnessPorts().fakeGithub.port}/__fixture/requests`
  );
  if (!response.ok) {
    throw new Error(`read fake github requests: ${response.status}`);
  }
  const answer = (await response.json()) as {
    snippets: Record<string, Record<string, number>>;
  };
  return answer.snippets;
}

/** Makes the local delivery reconcile succeed against an empty acme/widgets history, so a pass that
 * runs inside a test leaves the freshness row Live rather than red with the reconcile's error. Only
 * a test that asserts the row says Live needs it. Its opposite is delivery.e2e.ts's "the freshness
 * row shows a named reconcile failure" row, which seeds the same repository without `actions` from
 * its own body, so that every pass inside its window fails with the one error it asserts. A
 * deployed server has its own GitHub and is left as it is. */
export async function seedDeliveryReconcileGithub(): Promise<void> {
  if (process.env.PLAYWRIGHT_BASE_URL) return;
  await putFakeGithubRepos({
    "acme/widgets": {
      actions: "read",
      contents: "read",
      installation_id: 690,
      pull_requests: "read",
    },
  });
}

/** Clears every fake GitHub repository, the OAuth App, its users and their tokens, and releases
 *  every hold before the next scenario. A deployed run has no fake. */
export async function resetFakeGithub(): Promise<void> {
  if (process.env.PLAYWRIGHT_BASE_URL) return;
  await putFakeGithubRepos({});
  await fakeGithubCall("PUT", "/__fixture/oauth", null);
}

/** The fake GitHub's origin as Dispatch and a browser reach its web flow: the one run-server.sh
 *  hands the server as DISPATCH_GITHUB_WEB_ORIGIN. It is `localhost`, not `127.0.0.1`, so that it
 *  is another site than the Dispatch origin the single callback lands on, and a navigation from
 *  it to that callback is cross-site, as one from github.com is. */
export function fakeGithubWebOrigin(): string {
  return `http://localhost:${harnessPorts().fakeGithub.port}`;
}

/** Signs `context` in to the fake GitHub as `login`, as a person is signed in to github.com in
 *  their browser before they authorize an App: the cookie the fake's consent page reads, on the
 *  fake's own host. */
export async function signInToFakeGithub(context: BrowserContext, login: string): Promise<void> {
  await context.addCookies([
    { domain: "localhost", name: "fake_github_session", path: "/", sameSite: "Lax", value: login },
  ]);
}

/** Replaces the fake GitHub's OAuth App (its client id and its ONE registered callback) and its
 *  users, forgetting every token and hold of the seed before. */
export async function seedFakeGithubOAuth(seed: OAuthSeed): Promise<void> {
  await fakeGithubCall("PUT", "/__fixture/oauth", seed);
}

/** What the fake GitHub's OAuth side recorded since its seed (e2e/fake-github-oauth.ts,
 *  `oauthState`). Request records name each issued token by its numeric user and sequence alone;
 *  only `access_tokens` and `refresh_tokens` carry values, for the scans of pages, stored rows and
 *  logs. */
export interface FakeGithubOAuthState {
  readonly access_tokens: readonly {
    readonly value: string;
    readonly login: string;
    readonly sequence: number;
    readonly expires_at: number | null;
    readonly revoked: boolean;
  }[];
  readonly refresh_tokens: readonly {
    readonly value: string;
    readonly login: string;
    readonly used: boolean;
    readonly revoked: boolean;
  }[];
  readonly counts: Readonly<Record<string, number>>;
  readonly redirect_uris: readonly string[];
  readonly exchanges: readonly {
    readonly login: string;
    readonly pkce: boolean;
    readonly outcome: string;
  }[];
  readonly refreshes: readonly { readonly login: string; readonly outcome: string }[];
  /** Every repository read that carried an issued access token, live, expired or revoked, as it
   *  arrived, with how the fake answered it. */
  readonly user_reads: readonly RepositoryArrival[];
  /** Every `GET /user`, as it arrived. */
  readonly identity_reads: readonly IdentityArrival[];
  /** Each user's buckets, keyed by the numeric GitHub user id. */
  readonly buckets: Readonly<
    Record<
      string,
      {
        readonly user_id: number;
        readonly graphql: {
          readonly remaining: number;
          readonly used: number;
          readonly refused: number;
        };
        readonly core: {
          readonly remaining: number;
          readonly used: number;
          readonly refused: number;
        };
      }
    >
  >;
  readonly installation_buckets: Readonly<
    Record<string, { readonly remaining: number; readonly used: number; readonly refused: number }>
  >;
}

export async function fakeGithubOAuth(): Promise<FakeGithubOAuthState> {
  return (await fakeGithubCall("GET", "/__fixture/oauth")) as FakeGithubOAuthState;
}

/** Every throwaway token value the fake GitHub issued since its seed, access and refresh alike:
 *  what a row scans pages, stored rows and logs for. */
export async function issuedGithubTokens(): Promise<string[]> {
  const state = await fakeGithubOAuth();
  return [...state.access_tokens, ...state.refresh_tokens].map((token) => token.value);
}

/** Changes one fake GitHub user in place: what a refresh does, what `/user` answers, the
 *  repositories it may read. A supplied `repos` replaces the user's whole map, so a repository it
 *  leaves out, or `{}`, revokes that read (e2e/fake-github-oauth.ts, `changeUser`). */
export async function changeFakeGithubUser(
  login: string,
  change: Partial<FakeGithubUser>
): Promise<void> {
  await fakeGithubCall("PATCH", `/__fixture/github/users/${encodeURIComponent(login)}`, change);
}

/** Expires every live access token of `login` at the fake GitHub now, keeping its refresh
 *  tokens: from here on GitHub refuses each one, as it refuses a token whose lifetime ran out.
 *  Answers how many it expired. */
export async function expireFakeGithubAccessTokens(login: string): Promise<number> {
  return (
    (await fakeGithubCall("POST", "/__fixture/oauth/expire", { login })) as { expired: number }
  ).expired;
}

/** Sets what is left of a user's buckets (by `login`) or an installation's GraphQL bucket. */
export async function setFakeGithubRate(change: {
  readonly login?: string;
  readonly installation_id?: number;
  readonly graphql_remaining?: number;
  readonly core_remaining?: number;
}): Promise<void> {
  await fakeGithubCall("PATCH", "/__fixture/rate", change);
}

/** Changes one seeded repository in place (its visibility, its files), keeping every count. */
export async function patchFakeGithubRepo(
  fullName: string,
  change: Partial<FakeGithubRepo>
): Promise<void> {
  await fakeGithubCall("PATCH", `/__fixture/repos/${fullName}`, change);
}

/** Renames or transfers a seeded repository: it answers under `to` alone, with its numeric and
 *  node ids unchanged, and `from` names nothing. */
export async function renameFakeGithubRepo(from: string, to: string): Promise<void> {
  await fakeGithubCall("POST", "/__fixture/repos/rename", { from, to });
}

/** Deletes a seeded repository: every read of it answers GitHub's NOT_FOUND. */
export async function deleteFakeGithubRepo(fullName: string): Promise<void> {
  await fakeGithubCall("DELETE", `/__fixture/repos/${fullName}`);
}

/** One read of a repository's files or authority, over GraphQL or REST, as it arrived at the fake
 *  GitHub, refused ones included (e2e/fake-github-oauth.ts, `RepositoryArrival`): its kind, its
 *  transport, the credential that carried it (`installation`, `user:<numeric id>` with the token's
 *  sequence and state, `unknown` or `none`), for a file read the blob it named, and how the fake
 *  answered it. */
export type FakeGithubPreviewRead = RepositoryArrival;

/** Everything `GET /__fixture/requests` answers: preview reads in arrival order, the bootstrap
 *  counts kept apart from them, and each seeded repository's numeric and node ids. */
export interface FakeGithubRequests {
  readonly previews: readonly FakeGithubPreviewRead[];
  readonly bootstrap: Readonly<Record<string, number>>;
  readonly repositories: Readonly<
    Record<string, { readonly database_id: number; readonly node_id: string }>
  >;
  readonly snippets: Readonly<Record<string, Readonly<Record<string, number>>>>;
}

export async function fakeGithubRequests(): Promise<FakeGithubRequests> {
  return (await fakeGithubCall("GET", "/__fixture/requests")) as FakeGithubRequests;
}

/** The preview reads of `repo` since the last seed, every attempt of every kind together: the
 *  reads the cold-page budget counts. */
export async function previewReadsOf(repo: string): Promise<FakeGithubPreviewRead[]> {
  return (await fakeGithubRequests()).previews.filter((read) => read.repo === repo);
}

/** A hold on the fake GitHub's requests of one kind (e2e/fake-github-oauth.ts, `Hold`): each
 *  matching request waits until `release`, and answers what it would have answered on arrival. */
export interface FakeGithubHold {
  /** How many requests reached the hold so far. */
  arrived(): Promise<number>;
  release(): Promise<void>;
}

export async function holdFakeGithub(request: {
  readonly kind: "token_code" | "token_refresh" | "repository";
  readonly limit?: number;
  readonly login?: string;
  readonly repo?: string;
}): Promise<FakeGithubHold> {
  const { id } = (await fakeGithubCall("POST", "/__fixture/holds", request)) as { id: string };
  let released = false;
  return {
    arrived: async () => {
      const holds = (await fakeGithubCall("GET", "/__fixture/holds")) as {
        id: string;
        arrived: number;
      }[];
      return holds.find((hold) => hold.id === id)?.arrived ?? 0;
    },
    // A row releases its hold where its step needs it and again in its cleanup; the second is
    // nothing, rather than the fake's 404 for a hold it already ended.
    release: async () => {
      if (released) return;
      released = true;
      await fakeGithubCall("POST", `/__fixture/holds/${id}/release`);
    },
  };
}

async function fakeGithubCall(method: string, path: string, body?: unknown): Promise<unknown> {
  const response = await fetch(`http://127.0.0.1:${harnessPorts().fakeGithub.port}${path}`, {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: body === undefined ? {} : { "Content-Type": "application/json" },
    method,
  });
  if (!response.ok) {
    throw new Error(`fake github ${method} ${path}: ${response.status} ${await response.text()}`);
  }
  return response.status === 204 ? undefined : response.json();
}

async function putFakeGithubRepos(repos: Record<string, FakeGithubRepo>): Promise<void> {
  const response = await fetch(
    `http://127.0.0.1:${harnessPorts().fakeGithub.port}/__fixture/repos`,
    {
      body: JSON.stringify(repos),
      headers: { "Content-Type": "application/json" },
      method: "PUT",
    }
  );
  if (!response.ok) {
    throw new Error(`seed fake github: ${response.status}`);
  }
}
