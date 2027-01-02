export interface ActivityUnknown {
  readonly detail: string;
  readonly reason: string;
}

export type ActivityClaim<T> =
  | { readonly known: T; readonly unknown: ActivityUnknown | null }
  | { readonly known: null; readonly unknown: ActivityUnknown };

export const NO_REASON_GIVEN = "no_reason_given";

export const NO_REASON_DETAIL = "The answer gives this figure as not known and says no reason.";

function emptyFigure(figure: unknown): boolean {
  return (
    figure === null ||
    figure === undefined ||
    figure === 0 ||
    (Array.isArray(figure) && figure.length === 0)
  );
}

export function claimOf<T>(
  figure: T | null | undefined,
  unknown: ActivityUnknown | null | undefined
): ActivityClaim<T> {
  if (unknown === null || unknown === undefined) {
    return figure === null || figure === undefined
      ? { known: null, unknown: { detail: NO_REASON_DETAIL, reason: NO_REASON_GIVEN } }
      : { known: figure, unknown: null };
  }
  return emptyFigure(figure) ? { known: null, unknown } : { known: figure as T, unknown };
}
