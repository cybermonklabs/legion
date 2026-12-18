/** `bun e2e/tools/upload-line/drive-client.ts --url=<dispatch> --size=<bytes> --deadline-ms=<ms>
 *  [--tree=<root>] [--issue=<key>] [--token-file=<path>] [--session=<id>]`: one upload through
 *  `DispatchClient` (packages/envoy-client), the client of the `dispatch` command, for INFRA-5478's
 *  checks `k-forced` and `k-e2e`.
 *
 *  It loads `DispatchClient` from the tree at `--tree` (this kit's own repository when absent), so
 *  the one text of the kit runs `main`'s client from a checkout of the merge base and the head's
 *  from the head. The client is made as the tree makes it, with its own write pacing and so its
 *  own silence bound (`DISPATCH_WRITE_RETRY`, 20 s), and `--deadline-ms` as its call deadline: the
 *  `dispatch` command's is 60 s (`DISPATCH_TOOL_DEADLINE_MS`), and 300 s is a caller's with a
 *  budget of its own. It uploads `--size` bytes to `--issue`'s artifacts (CORE-1 when absent) as
 *  `UPLOAD_NAME`, under a bearer token read from `--token-file` (none where absent, which the
 *  stand-in takes), acting as the session `--session` where it is given.
 *
 *  It prints one JSON line (`ClientUpload`): the bound, the deadline, each attempt the client
 *  sent (its key, when it began and ended, and how: `answered <status>` or `failed: <error>`),
 *  the asks of how much Dispatch has read by status, the time the upload took and how it ended,
 *  `landed` or `failed` with the client's error. It exits 0 once it has printed that line, and 2
 *  for a bad command line. `run-matrix.ts` runs it for each `DispatchClient` case. */
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { parseArgs } from "node:util";

import type * as Bearer from "@legion/envoy-client/bearer";
import type * as DispatchHttp from "@legion/envoy-client/dispatch-http";

import {
  type DriverAsks,
  type DriverAttempt,
  errorText,
  KIT_TREE,
  type Mutable,
  RECEIVED_PATH,
  UPLOAD_NAME,
  wholeArgument,
} from "./kit";

export interface ClientUpload {
  readonly client: "DispatchClient";
  readonly tree: string;
  readonly url: string;
  readonly issue: string;
  readonly size: number;
  readonly boundMs: number;
  readonly deadlineMs: number;
  readonly startedAt: number;
  readonly endedAt: number;
  readonly ms: number;
  readonly ended: "landed" | "failed";
  readonly error: string | null;
  readonly attempts: readonly DriverAttempt[];
  readonly asks: DriverAsks;
}

export interface ClientDrive {
  readonly tree: string;
  readonly url: string;
  readonly issue: string;
  readonly size: number;
  readonly deadlineMs: number;
  readonly token: string;
  readonly session?: string | undefined;
}

export async function driveClient(drive: ClientDrive): Promise<ClientUpload> {
  // Imported by path, not by name: the tree is the run's to choose, `main`'s or the head's, and
  // the kit's own package names only the head's. The types are the kit's, which the two share.
  const source = join(drive.tree, "packages/envoy-client/src");
  const http: typeof DispatchHttp = await import(join(source, "dispatch-http.ts"));
  const bearer: typeof Bearer = await import(join(source, "bearer.ts"));
  const uploadPath = `/api/v1/issues/${drive.issue}/artifacts`;
  const attempts: Mutable<DriverAttempt>[] = [];
  const asks: DriverAsks = { sent: 0, answered: {}, failed: 0 };

  const seen = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const { pathname } = new URL(input instanceof Request ? input.url : input);
    const method = init?.method ?? (input instanceof Request ? input.method : "GET");
    if (method === "POST" && pathname === uploadPath) {
      const attempt: Mutable<DriverAttempt> = {
        n: attempts.length + 1,
        key: new Headers(init?.headers).get("Idempotency-Key"),
        startedAt: Date.now(),
        endedAt: null,
        ended: null,
      };
      attempts.push(attempt);
      try {
        const response = await fetch(input, init);
        attempt.ended = `answered ${response.status}`;
        return response;
      } catch (error) {
        attempt.ended = `failed: ${errorText(error)}`;
        throw error;
      } finally {
        attempt.endedAt = Date.now();
      }
    }
    if (!RECEIVED_PATH.test(pathname)) return fetch(input, init);
    asks.sent += 1;
    try {
      const response = await fetch(input, init);
      asks.answered[response.status] = (asks.answered[response.status] ?? 0) + 1;
      return response;
    } catch (error) {
      asks.failed += 1;
      throw error;
    }
  };

  const client = new http.DispatchClient(
    drive.url,
    bearer.bearerCredential(drive.token),
    Object.assign(seen, { preconnect: fetch.preconnect }),
    { deadlineMs: drive.deadlineMs }
  );
  const startedAt = Date.now();
  let error: string | null = null;
  try {
    await client.artifact(drive.issue, {
      name: UPLOAD_NAME,
      file: new Blob([new Uint8Array(drive.size).fill(97)]),
      ...(drive.session === undefined ? {} : { actor: { kind: "session", id: drive.session } }),
    });
  } catch (thrown) {
    error = errorText(thrown);
  }
  const endedAt = Date.now();
  return {
    client: "DispatchClient",
    tree: drive.tree,
    url: drive.url,
    issue: drive.issue,
    size: drive.size,
    boundMs: http.DISPATCH_WRITE_RETRY.silenceMs,
    deadlineMs: drive.deadlineMs,
    startedAt,
    endedAt,
    ms: endedAt - startedAt,
    ended: error === null ? "landed" : "failed",
    error,
    attempts,
    asks,
  };
}

const usage =
  "usage: bun e2e/tools/upload-line/drive-client.ts --url=<dispatch> --size=<bytes> " +
  "--deadline-ms=<ms> [--tree=<root>] [--issue=<key>] [--token-file=<path>] [--session=<id>]";

/** The command line's drive, or the usage and exit 2. */
function readArguments(): ClientDrive {
  try {
    const { values } = parseArgs({
      options: {
        url: { type: "string" },
        size: { type: "string" },
        "deadline-ms": { type: "string" },
        tree: { type: "string" },
        issue: { type: "string" },
        "token-file": { type: "string" },
        session: { type: "string" },
      },
      strict: true,
    });
    if (values.url === undefined) throw new Error("--url names the Dispatch to upload to");
    const tokenFile = values["token-file"];
    return {
      tree: resolve(values.tree ?? KIT_TREE),
      url: values.url,
      issue: values.issue ?? "CORE-1",
      size: wholeArgument("size", values.size),
      deadlineMs: wholeArgument("deadline-ms", values["deadline-ms"]),
      token: tokenFile === undefined ? "upload-line" : readFileSync(tokenFile, "utf8").trim(),
      session: values.session,
    };
  } catch (error) {
    console.error(`${error instanceof Error ? error.message : error}\n${usage}`);
    process.exit(2);
  }
}

if (import.meta.main) {
  console.log(JSON.stringify(await driveClient(readArguments())));
}
