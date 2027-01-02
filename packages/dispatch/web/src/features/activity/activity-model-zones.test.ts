import { expect, test } from "bun:test";

import type * as ActivityModel from "./activity-model";

test.each(["Pago_Pago", "Auckland"])(
  "day labels keep their calendar date in each time zone after the page opened in %s",
  async (opened) => {
    const previousZone = process.env.TZ;
    try {
      process.env.TZ = `Pacific/${opened}`;
      const model: typeof ActivityModel = await import(`./activity-model.ts?opened-in-${opened}`);
      for (const zone of ["Pacific/Pago_Pago", "Pacific/Auckland"]) {
        process.env.TZ = zone;
        for (const date of ["2026-12-28", "2025-12-28"]) {
          const [year, month, day] = date.split("-").map(Number);
          const local = new Date(year ?? 0, (month ?? 1) - 1, day);
          const expected = new Intl.DateTimeFormat(undefined, {
            day: "numeric",
            month: "long",
            weekday: "long",
            ...(year === 2026 ? {} : { year: "numeric" }),
          }).format(local);
          expect(model.dayLabel(date, "2026-12-31")).toBe(expected);
        }
      }
    } finally {
      if (previousZone === undefined) delete process.env.TZ;
      else process.env.TZ = previousZone;
    }
  }
);
