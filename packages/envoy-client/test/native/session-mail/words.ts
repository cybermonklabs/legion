import { expect } from "bun:test";
import type { SessionMailPageGap, SessionPlace } from "@legion/contracts/envoy-native";

export const SESSION = "01a2a80a-e8ad-7241-9081-1218b905fe00";
/** @internal The name of another session. */
export const sessionNo = (n: number) => `${SESSION.slice(0, -4)}${n.toString(16).padStart(4, "0")}`;
export const START = 1_800_000_000_000;
export const HOUR = 3_600_000;

export const at = (seq: number, log_seq: number, log_id = "log-1"): SessionPlace => ({
  seq: BigInt(seq),
  log_id,
  log_seq: BigInt(log_seq),
});
export const lost = (since: number, last?: number, mailbox_id = "mailbox-1") => ({
  gap_id: expect.stringMatching(/^[0-9a-f]{32}$/),
  kind: "lost",
  session: SESSION,
  mailbox_id,
  since: START + since,
  ...(last === undefined ? {} : { last_lost: BigInt(last) }),
});
export const openLost = (
  atMs: number,
  last?: number,
  mailbox_id = "mailbox-1"
): SessionMailPageGap => ({
  ...lost(atMs - 72 * HOUR, last, mailbox_id),
  open_start: true,
});

/** @internal The answer that no list counts, where the session's last entry is the `n`th writing, or none stands. */
export const noList = (n: number | null, came_by?: bigint) => ({
  status: "no_list" as const,
  last_write: n === null ? null : n.toString(16).padStart(32, "0"),
  ...(came_by === undefined ? {} : { came_by }),
});
