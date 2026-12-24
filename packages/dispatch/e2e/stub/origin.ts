import { harnessPort } from "../harness-ports";

export const stubPortVariable = "DISPATCH_E2E_STUB_PORT";

export const stubListening = new RegExp(
  String.raw`dispatch stub static server: listening http://127\.0\.0\.1:(?<${stubPortVariable}>[1-9][0-9]*)/`
);

export function stubOrigin(env: NodeJS.ProcessEnv = process.env): string {
  const { port } = harnessPort(
    env,
    stubPortVariable,
    "Playwright sets it from the line e2e/stub/static-server.ts prints."
  );
  return `http://127.0.0.1:${port}`;
}

export const recordedOrigin = "http://dispatch.stub";
