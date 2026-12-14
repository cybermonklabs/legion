/** Row entry lists for `e2e/machines.stub.e2e.ts`.
 *
 *  Every row opens the machines list, a machine or the Agents page, which read the shell's
 *  reads, the Inbox, the sessions and each session's ask counts; no page here writes, so no row
 *  leaves a request unanswered. The shell's reads are the smoke family's, the sessions are the
 *  row's state's own, and the ask counts, none in either state, are `machines`'. */
import type { RowSpec } from "../types";

const FILE = "machines.stub.e2e.ts";

/** The shell's reads beside the desktop sidebar's, the Inbox the machine page counts, and the
 *  asks part of the sidebar's Inbox number. */
const SHELL = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-inbox",
  "smoke-pinned-issues",
  "smoke-me-agents-state",
  "smoke-me-replies-count",
  "smoke-priorities-summary",
  "smoke-projects",
  "smoke-asks-waiting-count",
];

/** A row of the five machines. */
function fiveMachines(title: string): RowSpec {
  return {
    file: FILE,
    title,
    state: "machines",
    entries: [...SHELL, "machines-agents", "machines-session-ask-counts"],
  };
}

/** A row of the one drawn machine. */
function oneMachine(title: string): RowSpec {
  return {
    file: FILE,
    title,
    state: "machines-one",
    entries: [...SHELL, "machines-one-agents", "machines-session-ask-counts"],
  };
}

export const machinesRows: readonly RowSpec[] = [
  oneMachine(
    "the machines list names the machine with its session count and how many of those are in a pane @pr"
  ),
  fiveMachines(
    "a machine whose sessions are all outside tmux draws nothing and sends the reader to its agents @pr"
  ),
  fiveMachines(
    "a machine name several sessions share with different directories is marked a logical name @pr"
  ),
  oneMachine(
    "every control on a drawn machine page is a link to a page of the app, and every request it makes is a read @pr"
  ),
  fiveMachines(
    "at 1440 pixels the strip is one row, the drawing fills the width of the page, and every pane keeps its proportion @pr"
  ),
  fiveMachines("a session in a pane the drawn layout does not name is still accounted for @pr"),
  fiveMachines(
    "picking a window id two servers share draws the window of the server it was picked on, and leaves the other server where it was @pr"
  ),
  fiveMachines(
    "a deep link to one server's window draws that window and leaves the other server at its first @pr"
  ),
];
