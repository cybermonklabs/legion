import type { IssueDetails } from "@legion/contracts";
import {
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
} from "../dispatch-http";
import { type CommandContext, type DispatchToolResult, stringArg } from "./context";
import { refusalWithCode, unsettledWithAccount, withAccount } from "./failures";
import { issueUpdateCommand } from "./issues";

/** How many times one fold write is read and sent again after Dispatch refused it because the
 *  issue changed after the read it answered (409 ISSUE_CHANGED). */
const FOLD_WRITE_ATTEMPTS = 3;

/** What a fold stopped at a write that may have landed does next: each write is built from a fresh
 *  read, and one that would change nothing sends nothing. */
const RUN_AGAIN =
  "running the fold again reads each issue afresh and sends only the writes still missing";

/** The two relation lists of an issue a fold writes, as a read answers them. */
interface Links {
  readonly blocked_by: readonly string[];
  readonly merge_after: readonly string[];
}

function linksOf(issue: IssueDetails): Links {
  return { blocked_by: issue.blocked_by ?? [], merge_after: issue.merge_after ?? [] };
}

/** `list` with `from` replaced by `to`, each key once and sorted, as Dispatch stores a list. */
function retargeted(list: readonly string[], from: string, to: string): string[] {
  const kept = list.filter((key) => key !== from);
  if (list.includes(from)) kept.push(to);
  return [...new Set(kept)].sort();
}

function sameList(left: readonly string[], right: readonly string[]): boolean {
  return left.length === right.length && left.every((key, index) => key === right[index]);
}

/**
 * `dispatch fold`: fold the issue the call names into the carrier (`into`) and close it
 * (dispatch://INFRA-6597/artifact/plan-md, "Lifecycle cycles and folds"). The carrier is resolved
 * to its key as the issue is, so an `owner/repo#n` reference names the same issue as its key. A
 * folded issue that is already closed is refused before any write: its close released each issue
 * that waited on it, so there is nothing to carry. An open folded issue is folded in three steps:
 *
 * 1. The carrier takes each issue the folded issue merges after (its `merge_after`), but the two
 *    issues themselves. The folded issue's own `blocked_by` is not carried: each start
 *    prerequisite it held is the architect's to give the carrier, or not.
 * 2. Each open issue that waits on the folded issue, through blocked_by or merge_after, waits on
 *    the carrier instead in the same list; its other links stay. A closed issue keeps its link:
 *    closing deletes no link, a closed issue waits on nothing, and Dispatch refuses a link write
 *    to it (409 ISSUE_CLOSED).
 * 3. Both issues are read again; the folded issue closes, with its reason, only when the carrier
 *    holds every order and no open issue still waits on the folded issue.
 *
 * Each write is one PATCH carrying the sequence of the read it answers, and one Dispatch refuses
 * because the issue changed is read and sent again, FOLD_WRITE_ATTEMPTS attempts in all. Any
 * other refusal stops the fold with the folded issue open. The writes are separate PATCHes, not
 * one transaction, so a fold that stops says which writes landed, whatever stopped it: a refusal,
 * a write that may or may not have landed, a link write that landed without its answer, or an
 * error of the close, told in the three ways `issueUpdateCommand` tells a failed write.
 */
export async function foldCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, issue } = context;
  const folded = issue();
  const landed: string[] = [];
  // The closed issues that still name the folded issue, each left as it stands.
  const passedOver: string[] = [];
  // Stops the fold at `error`, which a read or a write of it met, `writing` naming the write
  // where one did: the folded issue stays open, and the writes that landed before it are named.
  // A link write that landed without its answer is a step of the fold and not its end, so it
  // stops the fold as a closing reason that landed so stops `issueUpdateCommand`.
  const stopped = (error: unknown, writing?: string): never => {
    const account = `${folded} stays open; ${
      landed.length === 0
        ? "no write before it landed"
        : `the writes before it landed: ${landed.join("; ")}`
    }`;
    const step = writing === undefined ? "a read of the fold" : `the write of ${writing}`;
    if (error instanceof DispatchWriteLandedError) {
      throw new Error(
        `${error.message} That was ${step}, so the fold stopped there: ${account}; ${RUN_AGAIN}.`,
        { cause: error }
      );
    }
    if (error instanceof DispatchServiceError) throw refusalWithCode(error, account);
    if (error instanceof DispatchWriteUnsettledError) {
      throw unsettledWithAccount(error, `${step} may or may not have landed`, account, RUN_AGAIN);
    }
    throw withAccount(error, account);
  };
  const carrier = await client
    .resolveIssue(stringArg(args, "into"))
    .catch((error: unknown) => stopped(error));
  if (carrier === folded) {
    throw new DispatchServiceError("FOLD_INPUT", 400, `${folded} cannot be folded into itself`);
  }
  const read = async (key: string): Promise<IssueDetails> => {
    try {
      return await client.getIssue(key);
    } catch (error) {
      return stopped(error);
    }
  };
  // One write of key's lists, built from a fresh read each attempt, sent with that read's
  // sequence. A write that would change nothing sends nothing, and so does one to an issue the
  // read finds closed where closed is "pass over", which counts it in passedOver.
  const write = async (
    key: string,
    next: (issue: IssueDetails) => Links,
    what: string,
    closed: "write" | "pass over" = "write"
  ): Promise<void> => {
    for (let attempt = 1; ; attempt++) {
      const current = await read(key);
      // A closed issue waits on nothing, and Dispatch refuses a write of its links.
      if (closed === "pass over" && (current.closed_at ?? null) !== null) {
        passedOver.push(key);
        return;
      }
      const before = linksOf(current);
      const after = next(current);
      const body = {
        ...(sameList(before.blocked_by, after.blocked_by)
          ? {}
          : { blocked_by: [...after.blocked_by] }),
        ...(sameList(before.merge_after, after.merge_after)
          ? {}
          : { merge_after: [...after.merge_after] }),
      };
      if (Object.keys(body).length === 0) return;
      try {
        await client.updateIssue(key, { ...body, expected_sequence: current.last_seq, actor });
        landed.push(`${key} ${what}`);
        return;
      } catch (error) {
        const changed = error instanceof DispatchServiceError && error.code === "ISSUE_CHANGED";
        if (!changed || attempt >= FOLD_WRITE_ATTEMPTS) stopped(error, `${key} (${what})`);
      }
    }
  };

  const foldedRead = await read(folded);
  if ((foldedRead.closed_at ?? null) !== null) {
    throw new DispatchServiceError(
      "FOLD_INPUT",
      400,
      `${folded} is already closed, so it cannot be folded: its close released the issues that waited on it, and there is nothing to carry`
    );
  }
  const orders = linksOf(foldedRead).merge_after.filter((key) => key !== folded && key !== carrier);
  // The carrier's own write: the orders it takes, and the folded issue out of both its lists. With
  // no order to take, it only drops the folded issue.
  await write(
    carrier,
    (current) => {
      const links = linksOf(current);
      return {
        blocked_by: links.blocked_by.filter((key) => key !== folded),
        merge_after: [
          ...new Set([...links.merge_after.filter((key) => key !== folded), ...orders]),
        ].sort(),
      };
    },
    orders.length === 0 ? `no longer waits on ${folded}` : "takes the merge order"
  );
  // The carrier is left out, so no dependent is the carrier, and none is made to wait on itself.
  const waiting = [...new Set([...(foldedRead.blocks ?? []), ...(foldedRead.merge_before ?? [])])]
    .filter((key) => key !== carrier)
    .sort();
  for (const dependent of waiting) {
    await write(
      dependent,
      (current) => {
        const links = linksOf(current);
        return {
          blocked_by: retargeted(links.blocked_by, folded, carrier),
          merge_after: retargeted(links.merge_after, folded, carrier),
        };
      },
      `waits on ${carrier}`,
      "pass over"
    );
  }

  // The closing read: the carrier holds every order, and no open issue waits on the folded one.
  const carrierAfter = linksOf(await read(carrier));
  const foldedAfter = await read(folded);
  const missing = orders.filter((key) => !carrierAfter.merge_after.includes(key));
  const still: string[] = [];
  for (const key of [
    ...new Set([...(foldedAfter.blocks ?? []), ...(foldedAfter.merge_before ?? [])]),
  ].sort()) {
    if (((await read(key)).closed_at ?? null) === null) still.push(key);
  }
  if (missing.length > 0 || still.length > 0) {
    stopped(
      new DispatchServiceError(
        "FOLD_INCOMPLETE",
        409,
        [
          missing.length === 0 ? "" : `${carrier} does not merge after ${missing.join(", ")}`,
          still.length === 0 ? "" : `${still.join(", ")} still wait on ${folded}`,
        ]
          .filter((part) => part !== "")
          .join("; ")
      )
    );
  }
  let closed: DispatchToolResult;
  try {
    closed = await issueUpdateCommand({
      ...context,
      args: { issue: folded, status: "done", reason: stringArg(args, "reason") },
    });
  } catch (error) {
    // The close is the fold's own last write: one that landed without its answer is the fold's
    // landing, which the caller reports as done. Every other error already says what the close
    // did, its reason's message included, and the fold adds the link writes before it.
    if (error instanceof DispatchWriteLandedError) throw error;
    const account =
      landed.length === 0
        ? "no write before the close landed"
        : `the writes before the close landed: ${landed.join("; ")}`;
    if (error instanceof DispatchServiceError) throw refusalWithCode(error, account);
    if (error instanceof DispatchWriteUnsettledError) throw unsettledWithAccount(error, account);
    throw withAccount(error, account);
  }
  const moved = landed.length === 0 ? "; no link changed" : `: ${landed.join("; ")}`;
  const kept =
    passedOver.length === 0
      ? ""
      : `; ${passedOver.map((key) => `${key} is closed and keeps its link to ${folded}`).join("; ")}`;
  return {
    ...closed,
    text: [`${folded} folded into ${carrier}${moved}${kept}`, closed.text].join("\n"),
    details: { ...closed.details, folded, into: carrier, moved: landed, passedOver },
  };
}
