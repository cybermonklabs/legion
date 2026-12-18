/** `bun --preload e2e/tools/upload-line/record-attempts.ts <program>`: records what a program's
 *  `fetch` sends of an upload, for `run-e2e.ts`, which runs the `dispatch` command under it.
 *
 *  It wraps the global `fetch` before the program loads, and changes nothing a request sends or
 *  receives: `DispatchClient` takes the global `fetch` when it is made, so each attempt of an
 *  upload (`POST /api/v{1,2}/issues/{key}/artifacts`) and each ask of how much of it Dispatch has
 *  read (`RECEIVED_PATH`) goes through the wrapper. It appends one JSON line to the file
 *  `UPLOAD_LINE_ATTEMPTS` names for each attempt once it has ended (`DriverAttempt`) and for each
 *  ask (`{ "ask": <status or "failed"> }`). With the variable unset it records nothing. */
import { appendFileSync } from "node:fs";

import { type DriverAttempt, errorText, type Mutable, RECEIVED_PATH } from "./kit";

const UPLOAD_PATH = /^\/api\/v[12]\/issues\/[^/]+\/artifacts$/;
const file = process.env.UPLOAD_LINE_ATTEMPTS;

if (file !== undefined && file !== "") {
  const sent = globalThis.fetch;
  let attempts = 0;
  const record = (line: object): void => appendFileSync(file, `${JSON.stringify(line)}\n`);
  const recorded = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const { pathname } = new URL(input instanceof Request ? input.url : input);
    const method = init?.method ?? (input instanceof Request ? input.method : "GET");
    if (method === "GET" && RECEIVED_PATH.test(pathname)) {
      try {
        const response = await sent(input, init);
        record({ ask: response.status });
        return response;
      } catch (error) {
        record({ ask: "failed" });
        throw error;
      }
    }
    if (method !== "POST" || !UPLOAD_PATH.test(pathname)) return sent(input, init);
    attempts += 1;
    const attempt: Mutable<DriverAttempt> = {
      n: attempts,
      key: new Headers(init?.headers).get("Idempotency-Key"),
      startedAt: Date.now(),
      endedAt: null,
      ended: null,
    };
    try {
      const response = await sent(input, init);
      attempt.ended = `answered ${response.status}`;
      return response;
    } catch (error) {
      attempt.ended = `failed: ${errorText(error)}`;
      throw error;
    } finally {
      attempt.endedAt = Date.now();
      record(attempt);
    }
  };
  globalThis.fetch = Object.assign(recorded, { preconnect: sent.preconnect });
}
