/** Row lists for the four rows of `e2e/zz-readback.stub.e2e.ts`, a spec file the repository does
 *  not hold: a check of the read-back guard adds it only in a scratch tree of its own.
 *
 *  Rows (a), (b), and (c) carry a 2xx write, so the value test's row check runs each of
 *  them against the real server. Row (d)'s comment write is refused 400 and asks for no row check. */
import type { RowSpec } from "../types";

const FILE = "zz-readback.stub.e2e.ts";

export const readbackRows: readonly RowSpec[] = [
  {
    file: FILE,
    title: "(a) a comment, then its issue's comments @pr",
    state: "readback",
    entries: ["readback-comment", "readback-issue-comments"],
  },
  {
    file: FILE,
    title: "(b) a snooze, then the Inbox @pr",
    state: "readback",
    entries: ["readback-snooze", "readback-inbox"],
  },
  {
    file: FILE,
    title: "(c) a comment, then the projects @pr",
    state: "readback",
    entries: ["readback-comment", "readback-projects"],
  },
  {
    file: FILE,
    title: "(d) a refused comment, then its issue's comments @pr",
    state: "readback",
    entries: ["readback-comment-refused", "readback-issue-comments"],
  },
];
