/** The worker thread `no-browser-rows.test.ts` builds each of its scans in: it answers
 *  `rowsOfFiles` over the directory and files that file hands it, and does nothing else.
 *
 * `bun test` collects only `*.test.ts` and its kin, so this module runs nowhere but in the worker
 * that file starts.
 */

import { parentPort, workerData } from "node:worker_threads";

import { rowsOfFiles } from "../no-browser-rows";

/** The two arguments of `rowsOfFiles`, as the test file hands them to the worker. */
export type RowsOfFilesRequest = {
  readonly directory: string;
  readonly files: readonly string[];
};

const { directory, files } = workerData as RowsOfFilesRequest;
parentPort?.postMessage(rowsOfFiles(directory, files));
