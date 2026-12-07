// R44, row N-7112-3 of `rows.json` (dispatch://INFRA-6472/spec#b-same-output): `answerFor` of
// `packages/envoy-client/test/fake-dispatch.ts` at the merge base, moved here unchanged and under
// its own name. `answer-for.test.ts` gives each input to it and to the fake's `answerFor` that
// replaced it.
import type { FakeDispatchCall, FakeDispatchOptions } from "../fake-dispatch";

/** `call`'s answer: the catch-all, else the route table, else Dispatch's own no-route 404. */
async function answerFor(options: FakeDispatchOptions, call: FakeDispatchCall): Promise<Response> {
  if (options.handler !== undefined) return await options.handler(call);
  const body = options.routes?.[call.url.pathname];
  return body === undefined
    ? Response.json({ code: "NOT_FOUND", error: call.url.pathname }, { status: 404 })
    : Response.json(body);
}

export { answerFor };
