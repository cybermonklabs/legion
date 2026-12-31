export const NO_TRANSPILER_CACHE = {
  BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
  ...(process.env["LEGION_CONTROL"] === undefined ? {} : { LEGION_CONTROL: process.env["LEGION_CONTROL"] }),
}
