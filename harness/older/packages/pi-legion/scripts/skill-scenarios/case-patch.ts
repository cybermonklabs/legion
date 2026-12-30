import { mkdir } from "node:fs/promises";
import { z } from "zod";
import { type Fetch, parseInstant } from "./production-dispatch";
import { commitId } from "./record-values";

export const REPOSITORY = "cybermonklabs/legion";

export type Checkout = (commit: string, directory: string) => Promise<void>;

export const gitEnvironment = {
  PATH: process.env.PATH,
  GIT_CONFIG_NOSYSTEM: "1",
  GIT_CONFIG_GLOBAL: "/dev/null",
  GIT_TERMINAL_PROMPT: "0",
  GIT_ALLOW_PROTOCOL: "https",
};

export async function caseGit(
  cwd: string,
  args: string[],
  {
    patch,
    env = gitEnvironment,
  }: {
    patch?: Blob;
    env?: Readonly<Record<string, string | undefined>>;
  } = {}
): Promise<string> {
  const command = args[0];
  const proc = Bun.spawn(["git", "-c", "core.hooksPath=/dev/null", ...args], {
    cwd,
    env,
    stdin: patch ?? "ignore",
    stdout: "pipe",
    stderr: patch === undefined ? "inherit" : "ignore",
  });
  const [status, stdout] = await Promise.all([proc.exited, new Response(proc.stdout).text()]);
  if (status !== 0) throw new Error(`git ${command} exited ${status}`);
  return stdout;
}

export async function applyRebuildPatch(
  commit: string,
  patch: string,
  cwd: string
): Promise<string> {
  const mail = new Blob([patch]);
  const info = await caseGit(cwd, ["mailinfo", "--encoding=UTF-8", "/dev/null", "/dev/null"], {
    patch: mail,
  });
  const name = /^Author: (.+)$/m.exec(info)?.[1];
  const email = /^Email: (.+)$/m.exec(info)?.[1];
  const date = /^Date: (.+)$/m.exec(info)?.[1];
  if (!name || !email || !date) throw new Error("the patch must name an author, email and date");
  await caseGit(cwd, ["am", "--no-3way", "--committer-date-is-author-date"], {
    patch: mail,
    env: {
      ...gitEnvironment,
      GIT_COMMITTER_NAME: name,
      GIT_COMMITTER_EMAIL: email,
    },
  });
  const [head, parent, ...others] = (await caseGit(cwd, ["show", "-s", "--format=%H %P", "HEAD"]))
    .trim()
    .split(" ");
  if (!head || head === commit || parent !== commit || others.length > 0) {
    throw new Error("the patch must produce exactly one commit with the case commit as its parent");
  }
  return commitId.parse(head);
}

type CommitSource = { origin?: string; env?: Readonly<Record<string, string | undefined>> };

const PUBLIC_ORIGIN = `https://github.com/${REPOSITORY}.git`;

export async function fetchPublic(
  commits: readonly string[],
  directory: string,
  { origin = PUBLIC_ORIGIN, env = gitEnvironment }: CommitSource = {}
): Promise<void> {
  await mkdir(directory);
  await caseGit(directory, ["init", "--quiet", "--template="], { env });
  await caseGit(directory, ["fetch", "--quiet", "--depth=1", "--no-tags", origin, ...commits], {
    env,
  });
}

const MAIN_ACTIVITY = `https://api.github.com/repos/${REPOSITORY}/activity?ref=refs%2Fheads%2Fmain&per_page=100`;

export function githubToken(env: Readonly<Record<string, string | undefined>>): string | undefined {
  return [env.GH_TOKEN, env.GITHUB_TOKEN].find((token) => token !== undefined && token !== "");
}

export class MainAtRefusal extends Error {}

const MainPush = z
  .object({
    before: commitId,
    after: commitId,
    ref: z.literal("refs/heads/main"),
    timestamp: z.string(),
  })
  .transform((push, context) => {
    const pushed = parseInstant(push.timestamp);
    if (pushed !== undefined) return { ...push, pushed };
    context.addIssue({ code: "custom", path: ["timestamp"], message: "not an RFC 3339 time" });
    return z.NEVER;
  });
type MainPush = z.infer<typeof MainPush>;

async function* mainPushes(read: Fetch, token: string | undefined): AsyncGenerator<MainPush> {
  const headers = {
    accept: "application/vnd.github+json",
    ...(token === undefined ? {} : { authorization: `Bearer ${token}` }),
  };
  let url: string | undefined = MAIN_ACTIVITY;
  while (url !== undefined) {
    const answer = await read(url, { headers });
    if (!answer.ok) throw new Error(`GET ${url} answered ${answer.status}`);
    const page = z.array(MainPush).safeParse(await answer.json().catch(() => undefined));
    if (!page.success) {
      throw new Error(
        `GET ${url} answered no page of main's pushes: ${z.prettifyError(page.error)}`
      );
    }
    yield* page.data;
    url = /<([^>]+)>;\s*rel="next"/.exec(answer.headers.get("link") ?? "")?.[1];
  }
}

const SECOND = 1_000_000_000n;

export function mainAtFrom(read: Fetch, token?: string): (at: string) => Promise<string> {
  return async (at) => {
    const moment = parseInstant(at);
    if (moment === undefined) throw new Error(`the moment ${at} is not an RFC 3339 time`);
    let later: MainPush | undefined;
    for await (const push of mainPushes(read, token)) {
      if (push.pushed > moment) {
        later = push;
        continue;
      }
      if (later !== undefined && later.before !== push.after) {
        throw new MainAtRefusal(
          `GitHub's activity of main holds no push between its push at ${push.timestamp}, which left it at ${push.after}, and its push at ${later.timestamp}, which starts at ${later.before}, so its tip at the moment ${at} is unknown`
        );
      }
      const near = [push, later].find(
        (each) =>
          each !== undefined &&
          (each.pushed > moment ? each.pushed - moment : moment - each.pushed) < SECOND
      );
      if (near !== undefined) {
        throw new MainAtRefusal(
          `main's push at ${near.timestamp}, which GitHub records to the second, is within a second of the moment ${at}`
        );
      }
      return push.after;
    }
    throw new MainAtRefusal(
      later === undefined
        ? "GitHub's activity of main holds no push"
        : `GitHub's activity of main reaches back only to its push at ${later.timestamp}, after the moment ${at}`
    );
  };
}

export const mainAtWith = (env: Readonly<Record<string, string | undefined>>) =>
  mainAtFrom(fetch, githubToken(env));

export async function checkoutDetached(
  commit: string,
  directory: string,
  env: CommitSource["env"] = gitEnvironment
): Promise<void> {
  await caseGit(directory, ["checkout", "--quiet", "--detach", commit], { env });
}

export function checkoutFrom(source: CommitSource = {}): Checkout {
  return async (commit, directory) => {
    await fetchPublic([commit], directory, source);
    await checkoutDetached(commit, directory, source.env);
  };
}
