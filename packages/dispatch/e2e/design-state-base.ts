import { execFileSync } from "node:child_process";
import { isDeepStrictEqual } from "node:util";
import type { StateCaller } from "../web/scripts/design-app";
import type { Branch, Reading, State } from "./design-state-checks";
import { unassignedBase } from "./design-state-words";

const git = (...args: string[]) => execFileSync("git", args, { encoding: "utf8" }).trimEnd();

export interface Citation {
  readonly path: string;
  readonly first: number;
  readonly last: number;
}

export function attachmentBase(caller: StateCaller, owned: Citation, lost: Citation) {
  const head = git("rev-parse", "--verify", `${process.env.DISPATCH_STATES_HEAD ?? "HEAD"}^{commit}`);
  const base = git("merge-base", head, process.env.DISPATCH_STATES_BASE ?? "origin/main");
  git("diff", "--quiet", head, "--", ":/packages/design", ":/packages/dispatch");
  if (base !== unassignedBase.revision ||
      git("rev-parse", `${base}:packages/dispatch/${caller.source}`) !== unassignedBase.sourceBlob) {
    throw new Error(`${caller.name} needs a fresh field baseline at ${base}`);
  }
  const read = ({ path, first, last }: Citation) => {
    const file = `${base}:packages/dispatch/${path}`;
    let lines: string[];
    try {
      lines = git("show", file).split("\n");
    } catch (cause) {
      throw new Error(`Unresolved ${file}`, { cause });
    }
    if (first < 1 || last < first || last > lines.length) throw new Error(`Unresolved ${path}:${first}-${last}`);
    return { reference: `${file}:${first}-${last}`, blob: git("rev-parse", file), excerpt: lines.slice(first - 1, last).join("\n") };
  };
  if (unassignedBase.caller !== caller.name) throw new Error(`Missing baseline for ${caller.name}`);
  const statusStyle = read({ path: "web/src/components/list/status.tsx", first: 73, last: 78 });
  const statusLabel = read({ path: "web/src/features/project/board-model.ts", first: 10, last: 11 });
  const triage = statusLabel.excerpt.match(/triage: "([^"]+)"/)?.[1];
  if (!triage || !statusStyle.excerpt.includes("uppercase")) {
    throw new Error(`${caller.name} cannot resolve the base status label at ${base}`);
  }
  const designWords = (fields: Reading["words"]) => fields.map(field => {
    if (field.name !== "status") return field;
    if (triage.toUpperCase() !== field.words) throw new Error(`${caller.name} base status changed`);
    return { name: field.name, words: triage };
  });
  const handoff = read(owned);
  const relinquished = read(lost);
  const removed = handoff.excerpt.includes("waitForElementToBeRemoved") &&
    handoff.excerpt.includes('queryByRole("link", { name: "CORE-7 · Loose end" })') &&
    relinquished.excerpt.includes('await expect(savedRow, "the write settled and its row is still listed").toHaveCount(0)') &&
    relinquished.excerpt.includes("await expect(rows).toHaveCount(1)");
  if (!removed || !handoff.excerpt.includes('name: "CORE-10 · Other loose end" })).toHaveFocus()') ||
      !relinquished.excerpt.includes("await attach.focus()") ||
      !relinquished.excerpt.includes("await expect(attach).toHaveCount(0)") ||
      !relinquished.excerpt.includes("await expectStillOnBody(page")) {
    throw new Error(`${caller.name} unsupported completion or focus at ${base}`);
  }
  const completion = { mode: "removed", owned: "next issue link", lost: "body" } as const;
  if (caller.completion !== completion.mode) throw new Error(`${caller.name} declared ${caller.completion}, base ${completion.mode}`);
  return {
    head, tree: git("rev-parse", `${head}^{tree}`), base, declared: caller.completion,
    completion, handoff, relinquished, statusStyle, statusLabel, baseline: unassignedBase,
    ready: designWords(unassignedBase.ready), saving: designWords(unassignedBase.saving),
  };
}

export function compareReading(label: string, state: State, baseline: Reading["words"], idle: Reading, observed: Reading) {
  for (const { name, words } of baseline) {
    const field = observed.words.find(item => item.name === name);
    if (!field) throw new Error(`${label} missing field ${name}`);
    if (field.words !== words) throw new Error(`${label} ${name} expected ${words}, got ${field.words}`);
  }
  if (!isDeepStrictEqual(observed.words, baseline)) throw new Error(`${label} changed order in row heading`);
  for (const [part, before] of Object.entries(idle.fragments)) {
    const after = observed.fragments[part];
    if (!after || after.length !== 4) throw new Error(`${label} missing ${part}`);
    // The saving label replaces the idle words. Its ink changes width inside the same button.
    const replacement = part.startsWith("attach word") && (state === "pending" || state === "retry");
    for (let index = 0; index < 4; index++) {
      const reference = replacement && index === 2 ? unassignedBase.savingInkWidth : before[index];
      if (!Number.isFinite(after[index]) || Math.abs(reference - after[index]) > 1) {
        throw new Error(`${label} moved ${part} from ${before} to ${after}`);
      }
    }
  }
  if (Object.keys(observed.fragments).length !== Object.keys(idle.fragments).length) {
    throw new Error(`${label} changed field fragments`);
  }
}

interface ReceiptFacts {
  readonly caller: string;
  readonly subject: string;
  readonly branch: Branch;
  readonly width: number;
  readonly expected: unknown;
  readonly expectedFocus: string;
}

export function checkReceipt(facts: ReceiptFacts, receipt: Record<string, unknown> | undefined) {
  if (!receipt) throw new Error(`${facts.caller} missing done receipt`);
  const expected = {
    ...facts, state: "done", method: "PATCH", url: `/api/v1/issues/${facts.subject}`, status: 200,
    actual: facts.expected, removed: true, focus: facts.expectedFocus,
  };
  for (const [name, value] of Object.entries(expected)) {
    if (!isDeepStrictEqual(receipt[name], value)) throw new Error(`${facts.caller} inconsistent receipt ${name}`);
  }
  if (Object.keys(receipt).length !== Object.keys(expected).length) throw new Error(`${facts.caller} unexpected done measurement`);
}
