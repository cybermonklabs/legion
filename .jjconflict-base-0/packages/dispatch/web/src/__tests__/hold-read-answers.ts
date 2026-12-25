import { Query } from "@tanstack/react-query";

const HELD = Symbol("held by hold-read-answers.ts");

type QueryFunction = ((...args: never[]) => unknown) & { [HELD]?: true };

function realTurn(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setImmediate(resolve);
  return promise;
}

const takeOptions = Query.prototype.setOptions;
Query.prototype.setOptions = function (this: Query, options) {
  takeOptions.call(this, options);
  const asked = this.options.queryFn as QueryFunction | undefined;
  if (typeof asked !== "function" || asked[HELD]) return;
  const held: QueryFunction = async (...args) => {
    const answer = await asked(...args);
    await realTurn();
    return answer;
  };
  held[HELD] = true;
  this.options = { ...this.options, queryFn: held as unknown as typeof this.options.queryFn };
};
