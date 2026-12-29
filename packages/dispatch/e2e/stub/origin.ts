export const stubPortVariable = "DISPATCH_E2E_STUB_PORT";

export const defaultStubPort = 4319;

export function stubPort(env: NodeJS.ProcessEnv = process.env): number {
  const named = (env[stubPortVariable] ?? "").trim();
  if (named === "") return defaultStubPort;
  const port = Number(named);
  if (!Number.isInteger(port) || port < 1 || port > 65_535) {
    throw new Error(
      `${stubPortVariable} must be a port number, not ${JSON.stringify(named)}. Unset it to serve ` +
        `the stubbed layer on ${defaultStubPort}.`
    );
  }
  return port;
}

export function stubOrigin(env: NodeJS.ProcessEnv = process.env): string {
  return `http://127.0.0.1:${stubPort(env)}`;
}

export const recordedOrigin = "http://dispatch.stub";
