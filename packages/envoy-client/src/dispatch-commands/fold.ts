import type { IssueDetails } from "@legion/contracts";
import { DispatchServiceError } from "../dispatch-http";
import { type CommandContext, type DispatchToolResult, stringArg } from "./context";
import { refusalWithCode } from "./failures";
import { issueUpdateCommand } from "./issues";

/** How many times one fold write is read and sent again after Dispatch refused it because the
 *  issue changed after the read it answered (409 ISSUE_CHANGED). */
export const FOLD_WRITE_ATTEMPTS = 3;

/** The two relation lists of an issue a fold writes, as a read answers them. */
interface Links {
  readonly blocked_by: readonly string[];
  readonly merge_after: readonly string[];
}

function linksOf(issue: IssueDetails): Links {
  return { blocked_by: issue.blocked_by ?? [], merge_after: issue.merge_after ?? [] };
}

/** `list` with `from` replaced by `to` where `to` is not the issue itself, each key once and
 *  sorted, as Dispatch stores a list. */
function retargeted(list: readonly string[], from: string, to: string, self: string): string[] {
  const kept = list.filter((key) => key !== from);
  if (list.includes(from) && to !== self) kept.push(to);
  return [...new Set(kept)].sort();
}

function sameList(left: readonly string[], right: readonly string[]): boolean {
  return left.length === right.length && left.every((key, index) => key === right[index]);
}

/**
 * `dispatch fold`: fold the issue the call names into the carrier (`into`) and close it, keeping
 * every wait the folded issue held or was held by (dispatch://INFRA-6597/artifact/plan-md,
 * "Lifecycle cycles and folds"):
 *
 * 1. The carrier takes each issue the folded issue merges after, but the two issues themselves.
 * 2. Each issue that waits on the folded issue, through blocked_by or merge_after, waits on the
 *    carrier instead in the same list; its other links stay.
 * 3. Both issues are read again; the folded issue closes, with its reason, only when the carrier
 *    holds every order and no issue still waits on the folded issue.
 *
 * Each write is one PATCH carrying the sequence of the read it answers, and one Dispatch refuses
 * because the issue changed is read and sent again, at most FOLD_WRITE_ATTEMPTS times. Any other
 * refusal stops the fold with the folded issue open. The writes are separate PATCHes, not one
 * transaction, so a fold that stops says which writes landed.
 */
export async function foldCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, issue } = context;
  const folded = issue();
  const carrier = stringArg(args, "into");
  if (carrier === folded) {
    throw new DispatchServiceError("FOLD_INPUT", 400, `${folded} cannot be folded into itself`);
  }
  const landed: string[] = [];
  const stopped = (error: unknown): never => {
    const account =
      landed.length === 0
        ? `${folded} stays open and no link changed`
        : `${folded} stays open; the writes before the refusal landed: ${landed.join("; ")}`;
    throw refusalWithCode(error, account);
  };
  const read = async (key: string): Promise<IssueDetails> => {
    try {
      return await client.getIssue(key);
    } catch (error) {
      return stopped(error);
    }
  };
  // One write of key's lists, built from a fresh read each attempt, sent with that read's
  // sequence. A write that would change nothing sends nothing.
  const write = async (
    key: string,
    next: (issue: IssueDetails) => Links,
    what: string
  ): Promise<void> => {
    for (let attempt = 1; ; attempt++) {
      const current = await read(key);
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
        if (!changed || attempt >= FOLD_WRITE_ATTEMPTS) stopped(error);
      }
    }
  };

  const foldedRead = await read(folded);
  const orders = linksOf(foldedRead).merge_after.filter((key) => key !== folded && key !== carrier);
  // The carrier's own write: the orders it takes, and the folded issue out of both its lists.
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
    "takes the merge order"
  );
  const waiting = [...new Set([...(foldedRead.blocks ?? []), ...(foldedRead.merge_before ?? [])])]
    .filter((key) => key !== carrier)
    .sort();
  for (const dependent of waiting) {
    await write(
      dependent,
      (current) => {
        const links = linksOf(current);
        return {
          blocked_by: retargeted(links.blocked_by, folded, carrier, dependent),
          merge_after: retargeted(links.merge_after, folded, carrier, dependent),
        };
      },
      `waits on ${carrier}`
    );
  }

  // The closing read: the carrier holds every order, and nothing waits on the folded issue.
  const carrierAfter = linksOf(await read(carrier));
  const foldedAfter = await read(folded);
  const missing = orders.filter((key) => !carrierAfter.merge_after.includes(key));
  const still = [...(foldedAfter.blocks ?? []), ...(foldedAfter.merge_before ?? [])];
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
  const closed = await issueUpdateCommand({
    ...context,
    args: { issue: folded, status: "done", reason: stringArg(args, "reason") },
  });
  return {
    ...closed,
    text: [
      `${folded} folded into ${carrier}${landed.length === 0 ? "; no link changed" : `: ${landed.join("; ")}`}`,
      closed.text,
    ].join("\n"),
    details: { ...closed.details, folded, into: carrier, moved: landed },
  };
}
