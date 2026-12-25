import type { EffectInput } from "./contract";

export const beforeChangeCase = {
  repository: "example/tools",
  changeKind: "merge",
  changeAt: "2026-01-20T05:41:44Z",
  revision: "a".repeat(40),
  number: 100,
  destination: "refs/heads/main",
  workflow: ".github/workflows/check.yaml",
  metric: "ci-wait",
  baseline: { from: "2026-01-01T00:00:00Z", to: "2026-01-08T00:00:00Z" },
  comparison: { from: "2026-01-13T00:00:00Z", to: "2026-01-20T00:00:00Z" },
  cutoff: "2026-01-20T06:00:00Z",
  criteria: {
    medianPercent: 75,
    medianMinutes: 10,
    p90Percent: 100,
    minSamples: 20,
    maxMissingPercent: 10,
    sourceKind: "change-record",
    source: "https://example.org/criteria",
  },
} satisfies EffectInput;
