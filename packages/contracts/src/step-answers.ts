import type { StepRecord } from "./dispatch-api";

export type StepRecordModels = Pick<StepRecord, "ended_at"> &
  Partial<Pick<StepRecord, "answers" | "result" | "set_model">>;

export function isActiveRun({
  ended_at,
  result,
}: Pick<StepRecordModels, "ended_at" | "result">): boolean {
  return ended_at === null && result === "";
}

export function setModelText(record: StepRecordModels): string | null {
  const setModel = record.set_model ?? "";
  return setModel === "" ? null : setModel;
}

export function answeredText(record: StepRecordModels): string {
  if (isActiveRun(record)) return "running";
  const answers = record.answers ?? null;
  if (answers === null) return "unknown";
  if (answers.length === 0) return "none";
  const calls = answers.reduce((sum, answer) => sum + answer.calls, 0);
  return answers
    .map(
      (answer) => `${answer.model}=${answer.calls}(${Math.round((100 * answer.calls) / calls)}%)`
    )
    .join(",");
}
