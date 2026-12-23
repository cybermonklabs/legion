import { test } from "@playwright/test";

export const measureFile = process.env.E2E_MEASURE_FILE ?? "";
export const measuring = measureFile !== "";

export type MeasuredPart = "reset-sql" | "reset-fakes" | "sign-in";

export async function measured<T>(part: MeasuredPart, body: () => Promise<T>): Promise<T> {
  if (!measuring) return body();
  try {
    test.info();
  } catch {
    return body();
  }
  return test.step(`measure:${part}`, body, { box: true });
}
