const mode = process.env["LEGION_TEST_SESSION_RANDOM"] ?? "0";
if (mode !== "0" && mode !== "high")
  throw new Error("LEGION_TEST_SESSION_RANDOM must be 0 or high");
const value = mode === "high" ? 0.999999 : 0;

export const draw = (): number => value;
