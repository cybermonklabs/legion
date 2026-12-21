/**
 * The records of a staged Inbox thread recording; `inbox-thread-parity-stage-rules.ts` holds the
 * rules that compare them.
 *
 * Direct opens are `first`, `closed`, `deleted-root`, and the setup opens recorded before
 * `legacy-source`, `legacy`, reader, withdrawal and own-send interactions. Each gets both candidate
 * captures against that same open's base completed result. A setup failure also fails the record
 * of the interaction that follows it, under that record's own key.
 * The ordinary post-placement records are `open`, `open-menu`, `legacy-source`, `legacy`, reader,
 * withdrawal and own-send records. A fold or action click opens no thread and has no open mark.
 * These ordinary interactions start after setup completes, and use the same state-settled rule
 * in both builds. They do not replace the held-placement cases: scroll, typing, selection, folds,
 * replies, answers and every base placed AskBlockCard action in the completed early form, then
 * release placement and check continuity and delayed-data freshness. Nor do eventual snapshots
 * replace the equal-delivery update proof.
 */
import type { ParityRecord, ParitySnapshot, Surface } from "./inbox-thread-parity-compare";
import type { CandidateFailure, ParityStage, StageFields } from "./inbox-thread-parity-stage-rules";

export type StagedParityRecord = ParityRecord & StageFields;

export interface StagedSnapshot extends Omit<ParitySnapshot, "records"> {
  records: StagedParityRecord[];
}

export type StageCapture =
  | { surface: Surface; failure?: undefined }
  | { surface?: Surface; failure: CandidateFailure };

/** What one open press yields: the base captures no mark. */
export interface OpenStages {
  mark?: StageCapture;
  placed: StageCapture;
}

function capturedRecord(
  key: string,
  stage: ParityStage,
  capture: StageCapture,
  press: boolean
): StagedParityRecord {
  return {
    key,
    stage,
    ...(press && stage === "placed" ? { press: true as const } : {}),
    ...(capture.surface === undefined ? {} : { surface: capture.surface }),
    ...(capture.failure === undefined ? {} : { failure: capture.failure }),
  };
}

/** The records of an open press's own result: its capture after placement and, in a candidate,
 *  its capture at the completed-result mark. */
export function pressRecords(key: string, opened: OpenStages): StagedParityRecord[] {
  return [
    capturedRecord(key, "placed", opened.placed, true),
    ...(opened.mark === undefined ? [] : [capturedRecord(key, "mark", opened.mark, true)]),
  ];
}

/** A surface captured after placement settles, past an interaction with the open result. */
export function placedRecord(key: string, capture: StageCapture): StagedParityRecord {
  return capturedRecord(key, "placed", capture, false);
}

/** A setup press has its own two captures; failure also belongs to the record it sets up. */
export function setupRecords(
  key: string,
  opened: OpenStages,
  pressKey = `${key}/setup`
): StagedParityRecord[] {
  const failure = opened.mark?.failure ?? opened.placed.failure;
  return [
    ...pressRecords(pressKey, opened),
    ...(failure === undefined ? [] : [{ key, stage: "placed" as const, failure }]),
  ];
}
