export interface SubjectToken {
  readonly token: string;
  readonly tokenType: string;
}

export interface TokenSource {
  read(signal?: AbortSignal): Promise<SubjectToken>;
  /** Printed during retries. Name settings rather than quoting unvalidated values. */
  describe(): string;
  readonly person?: string;
  spend?<T>(
    trade: (subject: SubjectToken) => Promise<T>,
    signal?: AbortSignal,
    leastLifeMs?: number
  ): Promise<T>;
}
