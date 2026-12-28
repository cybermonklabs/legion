import * as jestDomMatchers from "@testing-library/jest-dom/matchers";

interface MatcherContext {
  readonly utils: object;
}

interface MatcherOutcome {
  readonly pass: boolean;
  readonly message: () => string;
}

type Matcher = (
  this: MatcherContext,
  ...args: unknown[]
) => MatcherOutcome | Promise<MatcherOutcome>;

function boundProperties(source: object, receiver: object): Record<string, unknown> {
  const bound: Record<string, unknown> = {};
  for (let level: object | null = source; level !== null; level = Object.getPrototypeOf(level)) {
    for (const name of Object.getOwnPropertyNames(level)) {
      if (name === "constructor" || name in bound) continue;
      const value = (source as Record<string, unknown>)[name];
      bound[name] = typeof value === "function" ? value.bind(receiver) : value;
    }
  }
  return bound;
}

export function reportableJestDomMatchers(): Record<string, Matcher> {
  const wrapped: Record<string, Matcher> = {};
  for (const [name, matcher] of Object.entries(jestDomMatchers) as [string, Matcher][]) {
    if (typeof matcher !== "function") continue;
    wrapped[name] = function jestDomMatcher(this: MatcherContext, ...args: unknown[]) {
      const context = boundProperties(this, this);
      context.utils = boundProperties(this.utils, this.utils);
      return matcher.apply(context as unknown as MatcherContext, args);
    };
  }
  return wrapped;
}
