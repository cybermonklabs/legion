const control = process.env["LEGION_CONTROL"]

export const NO_TRANSPILER_CACHE = {
  BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
  ...(control === undefined ? {} : { LEGION_CONTROL: control }),
}
