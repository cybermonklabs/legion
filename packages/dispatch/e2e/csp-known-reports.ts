export interface KnownReport {
  readonly route: string;
  readonly directive: string;
  readonly blocked: string;
  readonly reason: string;
}

export const knownReports: readonly KnownReport[] = [];
