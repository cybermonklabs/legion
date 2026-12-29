export function caseHookTimeout(budgets: Readonly<Record<string, number>>): number | undefined {
  const target = process.env["LEGION_CASE_CAP_TARGET"];
  return target && Object.hasOwn(budgets, target) ? budgets[target] : undefined;
}
