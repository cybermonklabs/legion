export interface KeptRun {
  readonly id: string;
  readonly path: string;
  readonly typed: string;
}

let kept: KeptRun | undefined;

export function keptRun(path: string): KeptRun | undefined {
  return kept?.path === path ? kept : undefined;
}

export function keepRun(run: KeptRun): void {
  kept = run;
}

export function forgetRun(id: string): void {
  if (kept?.id === id) kept = undefined;
}

export function resetKeptRun(): void {
  kept = undefined;
}
