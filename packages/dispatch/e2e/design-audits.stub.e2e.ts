/** @stack stub the audits measure a synthetic DOM without reading the Dispatch API. */
import { expect, type Page, test } from "@playwright/test";

import { DESIGN_AUDITS, type DesignAudit, designFindings } from "./design-audits";

const root = "[data-audit-root]";
const clean = {
  button: "28px",
  extra: "",
  gap: "8px",
  text: "12px",
};

function auditPage({ button, extra, gap, text }: typeof clean): string {
  return `<!doctype html>
<style>
  body { margin: 0; font: 14px/20px sans-serif; }
  button { padding: 0 8px; margin: 0; border: 0; font: inherit; }
</style>
<main data-audit-root style="width: 1000px; padding: 16px">
  <div style="display: flex; gap: ${gap}; align-items: center">
    <button style="height: ${button}" type="button">Save</button>
    <svg height="16" viewBox="0 0 16 16" width="16"><circle cx="8" cy="8" r="6" /></svg>
    <span style="font-size: ${text}">Saved · now</span>
  </div>
  ${extra}
</main>`;
}

async function findings(page: Page): Promise<Partial<Record<DesignAudit, string[]>>> {
  const found: Partial<Record<DesignAudit, string[]>> = {};
  for (const audit of DESIGN_AUDITS) {
    if (audit === "presses") continue;
    const messages = await designFindings(page, root, audit);
    if (messages.length !== 0) found[audit] = messages;
  }
  return found;
}

const faults = [
  {
    audit: "controls",
    name: "a 40 px control",
    patch: { button: "40px" },
    text: "40 px, not 28 px",
  },
  { audit: "spacing", name: "a 13 px gap", patch: { gap: "13px" }, text: "columnGap 13px" },
  { audit: "type", name: "15 px text", patch: { text: "15px" }, text: "font-size 15px" },
  {
    audit: "overflow",
    name: "a 1500 px box in a 1000 px column",
    patch: {
      extra: '<div style="width: 1000px"><div style="width: 1500px; height: 8px"></div></div>',
    },
    text: "draws 500 px past its box 1000 px wide",
  },
] as const;

for (const { audit, name, patch, text } of faults) {
  test(`the design audits detect ${name} and no other fault @pr`, async ({ page }) => {
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.setContent(auditPage({ ...clean, ...patch }));
    const found = await findings(page);
    expect(Object.keys(found)).toEqual([audit]);
    expect(found[audit]?.join("\n")).toContain(text);
    await page.setContent(auditPage(clean));
    expect(await findings(page)).toEqual({});
  });
}
