import { realTimeDeadline } from "@legion/test-fixtures/deadline"

/**
 * The wait for a fact a promise carries in a row that holds Bun's fake clock
 * (`jest.useFakeTimers()`), where `settled` of `@legion/test-fixtures/wait` refuses to start: the
 * fake clock holds `performance.now()` and every timer the row sets still until the test advances
 * them, so a wait on those would never end. This one races the promise against the row's deadline
 * read in real time (`realTimeDeadline` of `@legion/test-fixtures/deadline`, which the
 * row-deadline preload armed when it marked the row), so a fact that never comes fails naming
 * itself before Bun's guard ends the row with no name.
 *
 * It resolves with the promise's value, a falsy one included, and rejects with the promise's own
 * error. It moves no fake time: a row whose scenario needs the clock moved advances it itself.
 */
export async function beforeTheRowsDeadline<T>(what: string, promise: PromiseLike<T>): Promise<T> {
  const deadline = realTimeDeadline(`the wait for ${what}`)
  return await Promise.race([
    promise,
    deadline.reached.then((): never => {
      throw new Error(
        `beforeTheRowsDeadline gave up waiting for ${what}, ${deadline.source}; ` +
          "the promise had not settled",
      )
    }),
  ])
}
