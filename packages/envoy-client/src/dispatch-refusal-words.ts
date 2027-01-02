import { normalizeUUID } from "./uuid";

export interface RefusalWording {
  readonly answered: {
    readonly code: string;
    readonly error?: string;
    readonly errorHolds?: string;
  };
  readonly printed: { readonly code: string; readonly error?: string };
}

export const PLAN_DOCUMENT_REFUSALS: readonly RefusalWording[] = [
  { answered: { code: "RUN_REPORT_CONFLICT" }, printed: { code: "STATE_STALE" } },
  { answered: { code: "RUN_REPORT_FORBIDDEN" }, printed: { code: "ROLE_HOLDER_FORBIDDEN" } },
];

export const ROUND_TRIP_REFUSALS: readonly RefusalWording[] = [
  { answered: { code: "REQUEST_TOO_LARGE" }, printed: { code: "CAP_EXCEEDED" } },
];

const DOCUMENT_SIZE_REFUSALS: readonly RefusalWording[] = [
  {
    answered: { code: "REQUEST_TOO_LARGE", errorHolds: "document too large to store" },
    printed: { code: "CAP_EXCEEDED" },
  },
];

export const EDIT_REFUSALS: readonly RefusalWording[] = [
  ...PLAN_DOCUMENT_REFUSALS,
  ...DOCUMENT_SIZE_REFUSALS,
];

export const UPLOAD_REFUSALS: readonly RefusalWording[] = [
  ...PLAN_DOCUMENT_REFUSALS,
  ...ROUND_TRIP_REFUSALS,
];

export function missingIssueRefusal(issue: string, error: string): RefusalWording {
  return {
    answered: { code: "ISSUE_NOT_FOUND", error: `no issue ${issue}` },
    printed: { code: "NOT_FOUND", error },
  };
}

export function missingCommentRefusals(id: string): readonly RefusalWording[] {
  return [
    {
      answered: { code: "COMMENT_NOT_FOUND", errorHolds: "no comment has the id " },
      printed:
        normalizeUUID(id) === undefined
          ? {
              code: "COMMENT_ID_INPUT",
              error: "comment id must be a whole uuid or a unique prefix of 8 characters or more",
            }
          : { code: "NOT_FOUND", error: "not found" },
    },
    { answered: { code: "COMMENT_NOT_FOUND" }, printed: { code: "NOT_FOUND" } },
  ];
}

export function missingMessageRefusals(id: string): readonly RefusalWording[] {
  return [
    {
      answered: { code: "MESSAGE_NOT_FOUND", error: `no message has the id ${id}` },
      printed: { code: "NOT_FOUND", error: "not found" },
    },
    { answered: { code: "MESSAGE_NOT_FOUND" }, printed: { code: "NOT_FOUND" } },
  ];
}

export function inWords<
  Refusal extends { readonly code: string | undefined; readonly error: string },
>(refusal: Refusal, words: readonly RefusalWording[]): Refusal {
  const wording = words.find(
    ({ answered }) =>
      answered.code === refusal.code &&
      (answered.error ?? refusal.error) === refusal.error &&
      refusal.error.includes(answered.errorHolds ?? "")
  );
  return { ...refusal, ...wording?.printed };
}
