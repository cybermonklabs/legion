import type { BrowserContext } from "@playwright/test";

import type {
  FakeGithubUser,
  IdentityArrival,
  OAuthSeed,
  RepositoryArrival,
} from "./fake-github-oauth";
import { harnessPorts, noFakeGithubPort } from "./harness-ports";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";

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
      app_id?: number | null;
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
  readonly workflows?: readonly string[];
  readonly workflow_runs?: Record<
    string,
    readonly { check_suite_id: number; event: string; id: number; path: string }[]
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

export async function seedFakeGithub(repos: Record<string, FakeGithubRepo>): Promise<void> {
  const { test } = await import("@playwright/test");
  test.skip(
    Boolean(process.env.PLAYWRIGHT_BASE_URL),
    "the fake GitHub is unavailable with PLAYWRIGHT_BASE_URL"
  );
  await putFakeGithubRepos(repos);
  await recordRepositoryIds(Object.keys(repos));
}

async function repositoriesOfFakeGithub(
  names: readonly string[],
  port: number,
  variable: string
): Promise<FakeGithubRequests["repositories"]> {
  try {
    return (await fakeGithubRequests()).repositories;
  } catch (cause) {
    const where = port === 0 ? `${variable} is unset` : `nothing answers on 127.0.0.1:${port}`;
    throw new Error(
      `the repository ids of ${names.join(", ")} come from the fake GitHub (e2e/fake-github.ts), and ${where}. A run with no fake GitHub sets ${variable}=${noFakeGithubPort}.`,
      { cause }
    );
  }
}

export async function recordRepositoryIds(names: readonly string[]): Promise<void> {
  if (process.env.PLAYWRIGHT_BASE_URL || names.length === 0) return;
  const { port, variable } = harnessPorts().fakeGithub;
  if (port === noFakeGithubPort) return;
  const wanted = new Set(names.map((name) => name.toLowerCase()));
  const statements = Object.entries(await repositoriesOfFakeGithub(names, port, variable))
    .filter(([name, { app_readable }]) => app_readable && wanted.has(name.toLowerCase()))
    .map(
      ([
        name,
        { database_id },
      ]) => `INSERT INTO project_repository_ids (project, repo, repository_id)
        SELECT n.project, lower(${sqlLiteral(name)}), ${Number(database_id)}
        FROM (SELECT key FROM projects WHERE lower(default_repo) = lower(${sqlLiteral(name)})
          UNION SELECT project_key FROM issues WHERE lower(repo) = lower(${sqlLiteral(name)})) n(project)
        ON CONFLICT (project, repo) DO UPDATE SET repository_id = excluded.repository_id
        WHERE project_repository_ids.repository_id IS NULL`
    );
  if (statements.length > 0) await sql(...statements);
}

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

export async function resetFakeGithub(): Promise<void> {
  if (process.env.PLAYWRIGHT_BASE_URL) return;
  await putFakeGithubRepos({});
  await fakeGithubCall("PUT", "/__fixture/oauth", null);
}

export function fakeGithubWebOrigin(): string {
  return `http://localhost:${harnessPorts().fakeGithub.port}`;
}

export async function signInToFakeGithub(context: BrowserContext, login: string): Promise<void> {
  await context.addCookies([
    { domain: "localhost", name: "fake_github_session", path: "/", sameSite: "Lax", value: login },
  ]);
}

export async function seedFakeGithubOAuth(seed: OAuthSeed): Promise<void> {
  await fakeGithubCall("PUT", "/__fixture/oauth", seed);
}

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
  readonly user_reads: readonly RepositoryArrival[];
  readonly identity_reads: readonly IdentityArrival[];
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

export async function issuedGithubTokens(): Promise<string[]> {
  const state = await fakeGithubOAuth();
  return [...state.access_tokens, ...state.refresh_tokens].map((token) => token.value);
}

export async function changeFakeGithubUser(
  login: string,
  change: Partial<FakeGithubUser>
): Promise<void> {
  await fakeGithubCall("PATCH", `/__fixture/github/users/${encodeURIComponent(login)}`, change);
}

export async function expireFakeGithubAccessTokens(login: string): Promise<number> {
  return (
    (await fakeGithubCall("POST", "/__fixture/oauth/expire", { login })) as { expired: number }
  ).expired;
}

export async function setFakeGithubRate(change: {
  readonly login?: string;
  readonly installation_id?: number;
  readonly graphql_remaining?: number;
  readonly core_remaining?: number;
}): Promise<void> {
  await fakeGithubCall("PATCH", "/__fixture/rate", change);
}

export async function patchFakeGithubRepo(
  fullName: string,
  change: Partial<FakeGithubRepo>
): Promise<void> {
  await fakeGithubCall("PATCH", `/__fixture/repos/${fullName}`, change);
}

export async function renameFakeGithubRepo(from: string, to: string): Promise<void> {
  await fakeGithubCall("POST", "/__fixture/repos/rename", { from, to });
}

export async function deleteFakeGithubRepo(fullName: string): Promise<void> {
  await fakeGithubCall("DELETE", `/__fixture/repos/${fullName}`);
}

export type FakeGithubPreviewRead = RepositoryArrival;

export interface FakeGithubRequests {
  readonly previews: readonly FakeGithubPreviewRead[];
  readonly bootstrap: Readonly<Record<string, number>>;
  readonly repositories: Readonly<
    Record<
      string,
      { readonly app_readable: boolean; readonly database_id: number; readonly node_id: string }
    >
  >;
  readonly snippets: Readonly<Record<string, Readonly<Record<string, number>>>>;
}

export async function fakeGithubRequests(): Promise<FakeGithubRequests> {
  return (await fakeGithubCall("GET", "/__fixture/requests")) as FakeGithubRequests;
}

export async function previewReadsOf(repo: string): Promise<FakeGithubPreviewRead[]> {
  return (await fakeGithubRequests()).previews.filter((read) => read.repo === repo);
}

export interface FakeGithubHold {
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
