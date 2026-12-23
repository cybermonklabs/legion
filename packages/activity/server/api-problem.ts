export interface FieldProblem {
  field: string;
  message: string;
  received?: unknown;
}

export function apiProblem(
  status: number,
  stage: string,
  message: string,
  details: { issues?: FieldProblem[]; operation?: string } = {}
) {
  return Response.json(
    { stage, message, error: message, ...details },
    {
      status,
      headers: { "Cache-Control": "no-store" },
    }
  );
}
