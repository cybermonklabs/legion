import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../src/dispatch-cli";
import { resetAdviceMemory } from "../src/dispatch-execute";
import { readFileText } from "../src/dispatch-file-text";
import { dispatchCliEnvironment } from "./dispatch-child-environment";
import { type DispatchStack, useDispatchStackDirectory } from "./dispatch-stack";

const { PATH: SHELL_PATH, DISPATCH_CLI_ENTRY } = process.env;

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
  runAs(session: string, command: string, args: readonly string[]): Promise<DispatchRun>;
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
      headers: { "Content-Type": "application/json", ...headers },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    });
    const text = await response.text();
    if (!response.ok) throw new Error(`${method} ${route}: ${response.status} ${text}`);
    return JSON.parse(text) as T;
  }

  const asPerson = <T>(method: string, route: string, body?: unknown): Promise<T> =>
    request<T>(method, route, body, { "X-Dispatch-User": person });

  const asMachine = <T>(method: string, route: string, body?: unknown): Promise<T> =>
    request<T>(method, route, body, { Authorization: `Bearer ${server().token}` });

  const createIssue = async (
    project: string,
    title: string,
    parent?: string
  ): Promise<CreatedIssue> => {
    const issue = await asPerson<CreatedIssue>("POST", "/api/v1/issues", {
      project,
      title,
      force: true,
      spec: options.spec,
      ...(parent === undefined ? {} : { parent }),
    });
    await asPerson("PATCH", `/api/v1/issues/${issue.key}`, { status: "in_progress" });
    return issue;
  };

  const upload = (issue: string, name: string, content: string): Promise<UploadedDocument> =>
    asPerson<UploadedDocument>("POST", `/api/v1/issues/${issue}/artifacts`, { name, content });

  const runAs = async (
    actingSession: string,
    command: string,
    args: readonly string[]
  ): Promise<DispatchRun> => {
    const env = dispatchCliEnvironment({
      path: SHELL_PATH,
      state: directories.state,
      session: actingSession,
      url: server().url,
      token: server().token,
    });
    if (!DISPATCH_CLI_ENTRY) {
      resetAdviceMemory();
      let stdout = "";
      let stderr = "";
      const code = await runDispatchCli([command, ...args], env, {
        cwd: process.cwd(),
        readText: readFileText,
        stdout: (text) => {
          stdout += text;
        },
        stderr: (text) => {
          stderr += text;
        },
      });
      return { code, stdout, stderr };
    }
    const child = Bun.spawn([DISPATCH_CLI_ENTRY, command, ...args], {
      env,
      stdout: "pipe",
      stderr: "pipe",
    });
    const [stdout, stderr, code] = await Promise.all([
      new Response(child.stdout).text(),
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
    await asMachine("PUT", `/api/v1/issues/${issue}/role-holders`, {
      holders: Object.entries(holders).map(([role, holder]) => ({ role, session: holder })),
      actor: { kind: "session", id: `legion-daemon:${project}` },
    });
  };

  return { asPerson, asMachine, createIssue, upload, docEdit, docEditOps, read, runAs, holdRoles };
}
