/**
 * Runs `run` with each named process setting set to its value in `values`, and puts each back as
 * it was, or removes it, once `run` returns or throws or, for a promise, once the promise settles.
 */
export function withSettings<T>(values: Readonly<Record<string, string>>, run: () => T): T {
  const saved = Object.keys(values).map((name) => [name, process.env[name]] as const);
  const restore = () => {
    for (const [name, value] of saved)
      if (value === undefined) delete process.env[name];
      else process.env[name] = value;
  };
  Object.assign(process.env, values);
  let result: T;
  try {
    result = run();
  } catch (error) {
    restore();
    throw error;
  }
  if (result instanceof Promise) return result.finally(restore) as T;
  restore();
  return result;
}
