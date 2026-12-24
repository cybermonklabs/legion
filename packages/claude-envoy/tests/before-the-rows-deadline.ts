import { realTimeDeadline } from "@legion/test-fixtures/deadline"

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
