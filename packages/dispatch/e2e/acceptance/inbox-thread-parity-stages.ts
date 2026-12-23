import type { ParityRecord, ParitySnapshot, Surface } from "./inbox-thread-parity-compare";
import type { CandidateFailure, ParityStage, StageFields } from "./inbox-thread-parity-stage-rules";

export type StagedParityRecord = ParityRecord & StageFields;

export interface StagedSnapshot extends Omit<ParitySnapshot, "records"> {
  records: StagedParityRecord[];
}

export type StageCapture =
  | { surface: Surface; failure?: undefined }
  | { surface?: Surface; failure: CandidateFailure };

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

export function pressRecords(key: string, opened: OpenStages): StagedParityRecord[] {
  return [
    capturedRecord(key, "placed", opened.placed, true),
    ...(opened.mark === undefined ? [] : [capturedRecord(key, "mark", opened.mark, true)]),
  ];
}

export function placedRecord(key: string, capture: StageCapture): StagedParityRecord {
  return capturedRecord(key, "placed", capture, false);
}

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
