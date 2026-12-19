/** `bun --preload e2e/tools/upload-line/record-attempts.ts <program>`: records what a program's
 *  `fetch` sends of an upload, for `run-e2e.ts`, which runs the `dispatch` command under it.
 *
 *  It puts the kit's `recordingFetch` in place of the global `fetch` before the program loads:
 *  `DispatchClient` takes the global `fetch` when it is made, so each attempt of an upload and each
 *  ask of how much of it Dispatch has read goes through it. It appends each `RecordedLine` as one
 *  JSON line to the file `UPLOAD_LINE_ATTEMPTS` names. With the variable unset it records
 *  nothing. */
import { appendFileSync } from "node:fs";

import { recordingFetch } from "./kit";

const file = process.env.UPLOAD_LINE_ATTEMPTS;

if (file !== undefined && file !== "") {
  globalThis.fetch = recordingFetch(globalThis.fetch, (line) =>
    appendFileSync(file, `${JSON.stringify(line)}\n`)
  );
}
