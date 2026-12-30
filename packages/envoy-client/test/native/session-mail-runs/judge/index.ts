import type { Finding, MakeJudge, Statement } from "../judging";
import { Dues, type Report } from "./dues";
import { endRules } from "./ends";
import { Facts } from "./facts";
import { listRules } from "./lists";
import { mailRules } from "./mail";
import { pauseRules, standstillRules } from "./pauses";
import { readRules } from "./reads";
import { receiptRules } from "./receipts";
import { SaveState } from "./save-state";
import { saveRules } from "./saves";

/** The judge of all statements, or of all but `without`. */
export function judgeOf(without?: Statement): MakeJudge {
  return (truth) => {
    const findings: Finding[] = [];
    const report: Report = (statement, half, text) => {
      if (statement !== without) findings.push({ statement, half, at: truth.now(), text });
    };
    const facts = new Facts(truth);
    const state = new SaveState(facts);
    const dues = new Dues(truth, report);
    const rules = [
      mailRules,
      readRules,
      receiptRules,
      listRules(state),
      saveRules(state),
      pauseRules,
      standstillRules,
      endRules,
    ].map((make) => make(facts, report, dues));
    return {
      findings,
      on: (event) => {
        const { known } = facts;
        const isPast = event.kind === "answer" && event.call.connection !== known?.connection;
        if (isPast) return;
        facts.tick();
        for (const rule of rules) rule(event);
        state.take(event);
        facts.take(event);
      },
      settle: () => dues.check(),
    };
  };
}
