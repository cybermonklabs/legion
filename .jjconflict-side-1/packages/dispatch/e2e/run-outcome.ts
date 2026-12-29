let recorded = false;
let failed = false;

export function recordRow(rowFailed: boolean): void {
  recorded = true;
  if (rowFailed) failed = true;
}

export function recordError(): void {
  failed = true;
}

export function runPassed(): boolean {
  return recorded && !failed;
}
