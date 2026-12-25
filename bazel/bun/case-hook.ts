// Shared hook sites use the literal budget of the action that loads them. Without
// a matching action the hook inherits Bun's default, just like an unlisted hook.
export function caseHookTimeout(budgets: Readonly<Record<string, number>>): number | undefined {
  const target = process.env["LEGION_CASE_CAP_TARGET"];
  return target && Object.hasOwn(budgets, target) ? budgets[target] : undefined;
}
