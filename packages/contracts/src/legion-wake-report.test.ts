import { describe, expect, test } from "bun:test";
import fixture from "../fixtures/legion-wake-report/delivery-ready.json";
import { DeliveryReadyRefusal, parseDeliveryReadyReport } from "./legion-wake-report";

function verdictOf(payload: string): object {
  try {
    return { accepted: parseDeliveryReadyReport(payload) };
  } catch (error) {
    if (error instanceof DeliveryReadyRefusal) return { refused: error.field };
    throw error;
  }
}

describe("parseDeliveryReadyReport answers each row of fixtures/legion-wake-report/delivery-ready.json", () => {
  for (const row of fixture.rows) {
    test(row.name, () => {
      const payload =
        row.payload ?? (row.recipe ?? []).map(({ text, times }) => text.repeat(times)).join("");
      expect(verdictOf(payload)).toStrictEqual(
        row.accepted === undefined ? { refused: row.refused } : { accepted: row.accepted }
      );
    });
  }
});
