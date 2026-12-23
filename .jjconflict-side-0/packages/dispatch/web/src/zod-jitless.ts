import { config } from "zod";

/** Zod parses without compiling a parser of its own, before any schema of the app is made.
 *
 *  Dispatch's Content-Security-Policy allows no `'unsafe-eval'`
 *  (packages/envoy/internal/dispatch/routes/page_headers.go). By default the first object schema
 *  Zod makes probes the page with `new Function("")`, and where that runs Zod builds each object's
 *  parser with `new Function` too (`allowsEval` and `jit` in zod/v4/core). Under the report-only
 *  policy each of those is reported to `/api/csp-reports` as if the app had run it, and under the
 *  enforced policy the probe fails and Zod parses jitless anyway. So the page sets `jitless` here:
 *  it parses the same way under either policy, and runs no code built from a string. A schema
 *  reads the setting when it is made, so `main.tsx` imports this module first. */
config({ jitless: true });
