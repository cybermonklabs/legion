const endedCodes = [
  ["API_V1_ENDED", "/api/v1/"],
  ["API_ROUTE_ENDED", "/api/v2/"],
] as const;

export const endedCodeNames = endedCodes.map(([code]) => code).join(" or ");

export interface ErrorAnswer {
  readonly body: string | null;
  readonly method: string;
  readonly pathname: string;
  readonly status: number;
}

export interface ErrorAnswers {
  readonly ended: { readonly route: string; readonly said: string }[];
  readonly refused: string[];
  readonly unread: { readonly route: string; readonly status: number }[];
}

export const noErrorAnswers = (): ErrorAnswers => ({ ended: [], refused: [], unread: [] });

function problemOf(body: string): { readonly code?: string; readonly error?: string } | null {
  try {
    return JSON.parse(body);
  } catch {
    return null;
  }
}

export function recordErrorAnswer(
  answers: ErrorAnswers,
  { body, method, pathname, status }: ErrorAnswer,
  releasePage: boolean
): void {
  const route = `${method} ${pathname}`;
  if (body === null) {
    answers.unread.push({ route, status });
    return;
  }
  const problem = problemOf(body);
  if (
    releasePage &&
    status === 410 &&
    endedCodes.some(([code, prefix]) => problem?.code === code && pathname.startsWith(prefix))
  ) {
    answers.ended.push({ route, said: problem?.error ?? "" });
  } else {
    answers.refused.push(`${route} answered ${status} ${problem?.code ?? "with no code"}`);
  }
}

export function refusalsOf({ ended, refused, unread }: ErrorAnswers): string[] {
  return [
    ...refused,
    ...unread
      .filter(({ route, status }) => status !== 410 || !ended.some((read) => read.route === route))
      .map(({ route, status }) => `${route} answered ${status} and its body could not be read`),
  ];
}
