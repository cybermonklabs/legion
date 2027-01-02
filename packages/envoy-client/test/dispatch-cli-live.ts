import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { testCall } from "@legion/test-fixtures/test-call";
import { type DispatchIdentity, dispatchCliEnvironment } from "./dispatch-child-environment";
import { type DispatchStack, useDispatchStackDirectory } from "./dispatch-stack";

const { PATH: SHELL_PATH, DISPATCH_CLI_ENTRY } = process.env;

const COMMAND: readonly string[] =
  DISPATCH_CLI_ENTRY === undefined || DISPATCH_CLI_ENTRY === ""
    ? [process.execPath, join(import.meta.dir, "..", "bin", "dispatch.ts")]
    : [DISPATCH_CLI_ENTRY];

export interface CreatedIssue {
  readonly key: string;
  readonly primary_artifact_id: string;
}

export interface UploadedDocument {
  readonly artifact: { readonly id: string };
  readonly version: { readonly number: number };
}

export interface DispatchCliDirectories {
  readonly stack: string;
  readonly state: string;
}

export function useDispatchCliDirectories(): DispatchCliDirectories {
  return {
    stack: useDispatchStackDirectory(),
    state: temporaryDirectory("dispatch-cli-live-state"),
  };
}

export interface DispatchCliLiveOptions {
  readonly stack: () => DispatchStack | undefined;
  readonly session: string;
  readonly person: string;
  readonly identity?: DispatchIdentity;
  readonly cliUrl?: () => string;
  readonly spec: string;
  readonly directories: DispatchCliDirectories;
}

export interface DispatchRun {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
}

export interface DispatchCliLive {
  asPerson<T>(method: string, route: string, body?: unknown): Promise<T>;
  asMachine<T>(method: string, route: string, body?: unknown): Promise<T>;
  createIssue(project: string, title: string, parent?: string): Promise<CreatedIssue>;
  upload(issue: string, name: string, content: string): Promise<UploadedDocument>;
  docEdit(issue: string, artifact: string, sentence: string): Promise<string>;
  docEditOps(issue: string, artifact: string, ops: readonly unknown[]): Promise<string>;
  read(issue: string, artifact: string): Promise<string>;
  runAs(
    session: string,
    command: string,
    args: readonly string[],
    onFirstLine?: () => void,
    token?: string
  ): Promise<DispatchRun>;
  holdRoles(issue: string, holders: Readonly<Record<string, string>>): Promise<void>;
}

export function dispatchCliLive(options: DispatchCliLiveOptions): DispatchCliLive {
  const { session, person, directories } = options;

  function server(): DispatchStack {
    const stack = options.stack();
    if (stack === undefined) throw new Error("the Dispatch stack did not start");
    return stack;
  }

  async function request<T>(
    method: string,
    route: string,
    body: unknown,
    headers: Readonly<Record<string, string>>
  ): Promise<T> {
    const response = await fetch(`${server().url}${route}`, {
      method,
      headers: { "Content-Type": "application/json", ...testCall, ...headers },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    });
    const text = await response.text();
    if (!response.ok) throw new Error(`${method} ${route}: ${response.status} ${text}`);
    return (text === "" ? undefined : JSON.parse(text)) as T;
  }

  let personCookie: Promise<string> | undefined;
  async function signIn(): Promise<string> {
    const signedIn = await fetch(
      `${server().url}/auth/_dev/signin?login=${encodeURIComponent(person)}`,
      { redirect: "manual" }
    );
    const cookie = signedIn.headers
      .getSetCookie()
      .find((header) => header.startsWith("dsession="))
      ?.split(";")[0];
    if (signedIn.status !== 302 || cookie === undefined) {
      throw new Error(`dev sign-in as ${person}: ${signedIn.status} ${await signedIn.text()}`);
    }
    return cookie;
  }

  const asPerson = async <T>(method: string, route: string, body?: unknown): Promise<T> => {
    if (options.identity !== "cookie-dev-signin") {
      return request<T>(method, route, body, { "X-Dispatch-User": person });
    }
    personCookie ??= signIn();
    personCookie.catch(() => {
      personCookie = undefined;
    });
    return request<T>(method, route, body, {
      Cookie: await personCookie,
      Origin: server().url,
    });
  };

  const asMachine = <T>(method: string, route: string, body?: unknown): Promise<T> =>
    request<T>(method, route, body, { Authorization: `Bearer ${server().token}` });

  const createIssue = async (
    project: string,
    title: string,
    parent?: string
  ): Promise<CreatedIssue> => {
    const issue = await asPerson<CreatedIssue>("POST", "/api/v2/issues", {
      project,
      title,
      force: true,
      spec: options.spec,
      ...(parent === undefined ? {} : { parent }),
    });
    await asPerson("PATCH", `/api/v2/issues/${issue.key}`, { status: "in_progress" });
    return issue;
  };

  const upload = (issue: string, name: string, content: string): Promise<UploadedDocument> =>
    asPerson<UploadedDocument>("POST", `/api/v1/issues/${issue}/artifacts`, { name, content });

  const runAs = async (
    actingSession: string,
    command: string,
    args: readonly string[],
    onFirstLine?: () => void,
    token?: string
  ): Promise<DispatchRun> => {
    const child = Bun.spawn([...COMMAND, command, ...args], {
      env: dispatchCliEnvironment({
        path: SHELL_PATH,
        state: directories.state,
        session: actingSession,
        url: options.cliUrl?.() ?? server().url,
        token: token ?? server().token,
      }),
      stdout: "pipe",
      stderr: "pipe",
    });
    let first = onFirstLine;
    const output = first
      ? child.stdout.pipeThrough(
          new TransformStream<Uint8Array, Uint8Array>({
            transform(chunk, controller) {
              if (first && chunk.includes(10)) {
                first();
                first = undefined;
              }
              controller.enqueue(chunk);
            },
          })
        )
      : child.stdout;
    const [stdout, stderr, code] = await Promise.all([
      new Response(output).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    return { code, stdout, stderr };
  };

  async function cli(command: string, issue: string, args: readonly string[]): Promise<string> {
    const { code, stdout, stderr } = await runAs(session, command, ["--issue", issue, ...args]);
    if (code !== 0 || stderr !== "") {
      throw new Error(`dispatch ${command} on ${issue} exited ${code}: ${stderr}${stdout}`);
    }
    return stdout.trimEnd();
  }

  const docEditOps = (issue: string, artifact: string, ops: readonly unknown[]): Promise<string> =>
    cli("doc-edit", issue, ["--artifact", artifact, "--ops-json", JSON.stringify(ops)]);

  const docEdit = (issue: string, artifact: string, sentence: string): Promise<string> =>
    docEditOps(issue, artifact, [{ op: "insert", markdown: sentence, after: "end" }]);

  const read = (issue: string, artifact: string): Promise<string> =>
    cli("read", issue, ["--artifact", artifact]);

  const holdRoles = async (
    issue: string,
    holders: Readonly<Record<string, string>>
  ): Promise<void> => {
    const project = issue.split("-", 1)[0];
    await asMachine("PUT", `/api/v2/issues/${issue}/role-holder-set`, {
      holders: Object.entries(holders).map(([role, holder]) => ({ role, session: holder })),
      actor: { kind: "session", id: `legion-daemon:${project}` },
    });
  };

  return { asPerson, asMachine, createIssue, upload, docEdit, docEditOps, read, runAs, holdRoles };
}
