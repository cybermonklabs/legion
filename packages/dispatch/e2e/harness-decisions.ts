import { tmpdir } from "node:os";
import { join } from "node:path";

export const usesFakeDecisions =
  process.env.DISPATCH_E2E_DECISIONS === "fake" && !process.env.PLAYWRIGHT_BASE_URL;

export interface FakeDeciderFiles {
  readonly cert: string;
  readonly dir: string;
  readonly token: string;
}

export function fakeDeciderFiles(port: number): FakeDeciderFiles {
  const dir = join(tmpdir(), `dispatch-e2e-decider-${port}`);
  return { cert: join(dir, "cert.pem"), dir, token: join(dir, "token") };
}
