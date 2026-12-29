import { closeSync, openSync, writeSync } from "node:fs";
import type { DispatchEnvironment } from "../../../packages/envoy-client/src/dispatch-config";
import { formatDispatchWarning } from "../../../packages/envoy-client/src/dispatch-warning";
import { messageFor } from "../../../packages/envoy-client/src/errors";
import {
  sessionConfigFile,
  sessionDispatchSettings,
} from "../../../packages/envoy-client/src/session-settings";

export type OperatorDispatch =
  | { readonly file: string; readonly url: string; readonly token: string }
  | { readonly file: string; readonly notice: string };

export async function operatorDispatch(
  env: DispatchEnvironment,
  cwd: string
): Promise<OperatorDispatch> {
  const file = sessionConfigFile("command", env);
  if (file.path === null) throw new Error(file.error);
  const { dispatch, warnings } = await sessionDispatchSettings(file, env, { cwd });
  for (const warning of warnings) process.stderr.write(`${formatDispatchWarning(warning)}\n`);
  if (dispatch.enabled) {
    if (dispatch.credential.scheme !== "Bearer") {
      throw new Error(
        `this machine's Dispatch credential is the access token it trades its own identity for at the secrets broker, which is bound to this process's key (DPoP) and refused presented as a bearer (RFC 9449 Section 7.2). This command hands on a static bearer that nothing renews, so it takes one of the operator's: set DISPATCH_TOKEN, or write dispatch.token in ${file.path}, with DISPATCH_TOKEN_BROKER unset`
      );
    }
    return { file: file.path, url: dispatch.url, token: dispatch.credential.secret() };
  }
  if (dispatch.error !== null) throw new Error(dispatch.error);
  return { file: file.path, notice: dispatch.notice };
}

function holdBearer(path: string, bearer: string): void {
  let fd: number;
  try {
    fd = openSync(path, "wx", 0o600);
  } catch (error) {
    throw new Error(`could not create the bearer file ${path}: ${messageFor(error)}`);
  }
  try {
    writeSync(fd, bearer);
  } finally {
    closeSync(fd);
  }
}

if (import.meta.main) {
  const bearerFile = process.argv[2];
  if (bearerFile === undefined || bearerFile === "") {
    process.stderr.write("usage: bun scripts/e2e/lib/operator-dispatch.ts <bearer file>\n");
    process.exit(2);
  }
  try {
    const resolved = await operatorDispatch(process.env, process.cwd());
    if ("token" in resolved) {
      holdBearer(bearerFile, resolved.token);
      process.stdout.write(`${JSON.stringify({ file: resolved.file, url: resolved.url })}\n`);
    } else {
      process.stdout.write(`${JSON.stringify(resolved)}\n`);
    }
  } catch (error) {
    process.stdout.write(`${JSON.stringify({ error: messageFor(error) })}\n`);
    process.exitCode = 1;
  }
}
