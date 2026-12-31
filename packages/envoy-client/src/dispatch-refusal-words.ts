import { DOCUMENT_TOO_LARGE, NO_ISSUE } from "@legion/contracts";

export interface RefusalWording {
  readonly answered: {
    readonly code: string;
    readonly error?: string;
    readonly errorStart?: string;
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

export const DOCUMENT_WRITE_REFUSALS: readonly RefusalWording[] = [
  {
    answered: { code: "REQUEST_TOO_LARGE", errorStart: DOCUMENT_TOO_LARGE },
    printed: { code: "CAP_EXCEEDED" },
  },
];

export const EDIT_REFUSALS: readonly RefusalWording[] = [
  ...PLAN_DOCUMENT_REFUSALS,
  ...DOCUMENT_WRITE_REFUSALS,
];

export const UPLOAD_REFUSALS: readonly RefusalWording[] = [
  ...PLAN_DOCUMENT_REFUSALS,
  ...ROUND_TRIP_REFUSALS,
];

export const LIVE_TEXT_REFUSALS: readonly RefusalWording[] = [
  {
    answered: { code: "ARTIFACT_NOT_FOUND" },
    printed: {
      code: "ARTIFACT_TEXT_NOT_FOUND",
      error:
        "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them.",
    },
  },
];

const VERSION_MAX = 2_147_483_647;

export function missingVersionRefusals(version: number): readonly RefusalWording[] {
  return [
    {
      answered: { code: "VERSION_NOT_FOUND" },
      printed:
        version > VERSION_MAX
          ? {
              code: "INVALID_VERSION",
              error: `version number must be from 1 to ${VERSION_MAX}`,
            }
          : { code: "NOT_FOUND", error: "not found" },
    },
  ];
}

export const SPEC_FORM_REFUSALS: readonly RefusalWording[] = [
  {
    answered: { code: "INVALID_QUERY" },
    printed: { code: "INVALID_QUERY", error: "version must be a whole number of 1 or more" },
  },
];

export function missingIssueRefusal(issue: string, error: string): RefusalWording {
  return {
    answered: { code: "ISSUE_NOT_FOUND", error: `${NO_ISSUE}${issue}` },
    printed: { code: "NOT_FOUND", error },
  };
}

export function inWords<Refusal extends { readonly code: string | undefined; error: string }>(
  refusal: Refusal,
  words: readonly RefusalWording[]
): Refusal {
  const wording = words.find(
    ({ answered }) =>
      answered.code === refusal.code &&
      (answered.error ?? refusal.error) === refusal.error &&
      refusal.error.startsWith(answered.errorStart ?? "")
  );
  return { ...refusal, ...wording?.printed };
}
