import type { WriteRequest } from "../../api/client";
import type { Unseen } from "./keyed-write";
import type { Presentation } from "./write-storage";

export type WriteState =
  | { readonly status: "queued" }
  | { readonly status: "sending" }
  | { readonly status: "late"; readonly stopping: boolean }
  | { readonly status: "refused"; readonly refusal: Error; readonly claimed: boolean }
  | { readonly status: "made"; readonly answer: unknown };

export interface WriteBase<D = unknown> {
  readonly id: number;
  readonly key: string;
  readonly pressedKey: string;
  readonly kind: string;
  readonly login: string | undefined;
  readonly keyed: boolean;
  readonly label: string;
  readonly made: string;
  readonly presentation: Presentation;
  readonly subject: string | undefined;
  readonly about?: string | undefined;
  readonly done?: readonly string[] | undefined;
  readonly target: string | undefined;
  readonly issue: string | undefined;
  readonly pressedAt: number;
  readonly firstPressedAt?: number | undefined;
  readonly joined: number;
  readonly sent: boolean;
  readonly uploaded: number | undefined;
  readonly retried: boolean;
  readonly resumed: boolean;
  readonly signingOutElsewhere: boolean;
  readonly stored: boolean;
  readonly unseen: Unseen | undefined;
  readonly detail: D;
}

export type Write<D = unknown> = WriteBase<D> & WriteState;

export function isLive(write: Write): boolean {
  return write.status === "queued" || write.status === "sending" || write.status === "late";
}

export type RefusedWrite = Extract<Write, { readonly status: "refused" }>;

export function isRefused(row: Write): row is RefusedWrite {
  return row.status === "refused";
}

export function firstPress({ firstPressedAt, pressedAt }: Write): number {
  return firstPressedAt ?? pressedAt;
}

export function byFirstPress(a: Write, b: Write): number {
  return firstPress(a) - firstPress(b) || a.id - b.id;
}

export function lastMadeOf<W extends Write>(rows: readonly W[]): W | undefined {
  return rows.reduce<W | undefined>(
    (last, row) => (last === undefined || byFirstPress(row, last) > 0 ? row : last),
    undefined
  );
}

export function baseOf<D>(write: Write<D>): WriteBase<D> {
  const { about, detail, done, firstPressedAt, id, issue, joined, key, keyed, kind } = write;
  const { label, login } = write;
  const { made, presentation, pressedAt, pressedKey, resumed, retried, sent } = write;
  const { signingOutElsewhere, stored, subject, target, unseen, uploaded } = write;
  return {
    about,
    detail,
    done,
    firstPressedAt,
    id,
    issue,
    joined,
    key,
    keyed,
    kind,
    label,
    login,
    made,
    presentation,
    pressedAt,
    pressedKey,
    resumed,
    retried,
    sent,
    signingOutElsewhere,
    stored,
    subject,
    target,
    unseen,
    uploaded,
  };
}

export type WriteOutcome =
  | {
      readonly kind: "landed";
      readonly write: Write;
      readonly answer: unknown;
      readonly readBack?: Promise<void>;
      readonly request?: WriteRequest;
    }
  | {
      readonly kind: "refused";
      readonly write: Write;
      readonly refusal: Error;
      readonly readBack?: Promise<void>;
    }
  | { readonly kind: "discarded"; readonly write: Write };

export type IssueWritePhase = "out" | "landed" | "refused" | "discarded";

export type IssueWriteListener = (
  phase: IssueWritePhase,
  write: Write,
  refreshedAll: boolean
) => void;
