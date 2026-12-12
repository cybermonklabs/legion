import { derivedResult, type NarrowedCheckBlock, type StandingResult } from "@legion/contracts";

import type { CheckBlock, CheckResult } from "../../api/types";
import { resultRoleWords } from "./check-facts";
import type { NodeFact } from "./issue-tree";
import {
  CHECK_WHEN_WORDS,
  NODE_STATE_WORDS,
  RESULT_STANDS_WORDS,
  RESULT_VERDICT_WORDS,
} from "./page-words";
import { speaksForTheCheckNow } from "./statement-rules";

/**
 * What a check and a recorded result hold that their rows have no line for, as the facts their
 * bodies draw.
 *
 * Pure, over the results read alone, so the body of a check is the same wherever the tree draws
 * it. Two rules decide what is here:
 *
 * - **A check draws all four of its attributes, blank or not.** That a check names no negative
 *   control is itself what a reader came to see, so the fact keeps its name with no value. A
 *   check CI proves also names the CI run that proves it, and, where the read of that run the
 *   check's `ci` names derived no result, the server's sentence saying why (`ci`, which the
 *   server gives no other check).
 * - **A result draws only what it recorded.** `Failed 0`, `Skipped 0` and `Excluded 0` took
 *   three rows under every pass on the old tab, so a count is drawn when it counts something,
 *   and a commit Dispatch could not place is drawn not at all.
 *
 * A `when` reads as words, a `run` as a command with its own copy control, and a screenshot as
 * a picture through the bytes route the page already serves.
 *
 * These facts read the new page's word list (`page-words.ts`), so they live apart from
 * `check-facts.ts`, which today's Verification tab imports: that file holds `resultRoleWords`
 * alone, so the word list stays out of the chunks today's page loads.
 */

/** The four attributes of a check, in the order its body draws them, with the CI run that proves
 *  it after its own `run` where the server reads one. The check's `ci` is the read of that run at
 *  one head, and the result that read derived is the one `ci.result` names (`derivedResult`),
 *  drawn as a recorded one is, under the check. Where that read derived none, the body says why in
 *  the server's own words (`ci.detail`), whatever other result the check holds, such as one
 *  derived at another head. A block that carries `ci_check` and holds a recorded result is no
 *  check CI proves, and the server gives it no `ci`: it reads as the ordinary check it is.
 *  A check read without its words (`NarrowedCheckBlock.words_omitted`) holds no `run` and no
 *  `negative_control`, and draws neither, since a blank one would say the check names none. */
export function checkFacts(check: CheckBlock | NarrowedCheckBlock): NodeFact[] {
  const when: Readonly<Record<string, string>> = CHECK_WHEN_WORDS;
  const facts: NodeFact[] = [
    { draw: "word", name: "when", value: when[check.when] ?? "" },
    { draw: "text", name: "surface", value: check.surface },
  ];
  if (check.run !== undefined) facts.push({ draw: "command", name: "run", value: check.run });
  if (check.ci !== undefined) {
    facts.push({ draw: "text", name: "ci_check", value: check.ci.run });
    if (derivedResult(check.ci, check.results ?? []) === undefined) {
      facts.push({ draw: "text", name: "ci_unproved", value: check.ci.detail });
    }
  }
  if (check.negative_control !== undefined) {
    facts.push({ draw: "text", name: "negative_control", value: check.negative_control });
  }
  return facts;
}

/** The verdict and standing fields shared by whole and standing-only results. */
function resultStandingFacts(result: CheckResult | StandingResult): NodeFact[] {
  // "Up to date" means two things: the result speaks for its check now, against the words it
  // proved and counted by the server (`statement-rules.ts`'s `speaksForTheCheckNow`), and it is
  // at the commit the work stands at. One that no longer speaks for its check is out of date
  // whatever its commit is, so that is read before where its commit stands. The server reads
  // each per result (`results_comparison.go`, `results_deploys.go`).
  const stands = !speaksForTheCheckNow(result)
    ? NODE_STATE_WORDS.check.older
    : result.commit_stands === undefined
      ? undefined
      : RESULT_STANDS_WORDS[result.commit_stands.answer];
  const verdicts: Readonly<Record<string, string>> = RESULT_VERDICT_WORDS;
  const facts: NodeFact[] = [
    { draw: "word", name: "verdict", value: verdicts[result.verdict] ?? result.verdict },
  ];
  if (stands !== undefined) facts.push({ draw: "word", name: "stands", value: stands });
  // The server's own reason, as the Verification tab ends a result's entry with it: a reading
  // recorded before the current deploy of the program its check reads, or at a commit that deploy
  // does not run, which no reading of the page counts (`statement-rules.ts`'s `standingResults`).
  const notCounted = result.not_counted ?? "";
  if (notCounted !== "") facts.push({ draw: "text", name: "not_counted", value: notCounted });
  return facts;
}

/** What one recorded result says of itself: its verdict, whether it still speaks for the work,
 *  why it counts for nothing where the server says it does (`not_counted`), who ran it where and
 *  how, the commit it ran at, what it counted, and its screenshots. The result's own `observed`
 *  is the node's text and is no fact of its own. The role is drawn always, in words where the
 *  recording session held none (`resultRoleWords`). */
export function resultFacts(result: CheckResult): NodeFact[] {
  const facts = resultStandingFacts(result);
  facts.push({ draw: "text", name: "role", value: resultRoleWords(result) });
  if (result.surface !== "") facts.push({ draw: "text", name: "surface", value: result.surface });
  if (result.run !== "") facts.push({ draw: "command", name: "run", value: result.run });
  for (const [name, value] of [
    ["commit", result.commit_sha],
    ["negative_control", result.negative_control],
  ] as const) {
    if (value !== "") facts.push({ draw: "text", name, value });
  }
  for (const [name, count] of [
    ["failed", result.failed],
    ["skipped", result.skipped],
    ["excluded", result.excluded],
  ] as const) {
    if (count > 0) facts.push({ draw: "text", name, value: String(count) });
  }
  for (const screenshot of result.screenshots ?? []) {
    facts.push({ draw: "picture", name: "screenshot", value: screenshot });
  }
  return facts;
}

/** What a result read with its standing fields alone says of itself (`StandingResult`,
 *  its verdict, whether it still speaks for the work, why it counts for nothing (`not_counted`),
 *  and the commit it ran at, each by `resultFacts`' rule. Who ran it, how, what it counted and saw
 *  are no part of that read, so none is drawn until a read of the whole result holds them. */
export function standingResultFacts(result: StandingResult): NodeFact[] {
  const facts = resultStandingFacts(result);
  if (result.commit_sha !== "")
    facts.push({ draw: "text", name: "commit", value: result.commit_sha });
  return facts;
}
