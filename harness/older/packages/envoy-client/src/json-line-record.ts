import { appendFileSync } from "node:fs";

export function jsonLineRecord<T>(
  env: Record<string, string | undefined>,
  variable: string
): ((step: T) => void) | undefined {
  const file = env[variable];
  if (file === undefined || file === "") return undefined;
  return (step) => {
    try {
      appendFileSync(file, `${JSON.stringify(step)}\n`);
    } catch {}
  };
}
