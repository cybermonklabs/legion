import { beforeAll, describe, expect, test } from "bun:test";
import { IDEMPOTENCY_KEY_COMMITTED } from "@legion/contracts";
import type * as DispatchHttp from "../dispatch-http";
import type * as Transport from "../transport";

// Each error class these two modules brand is tested across two copies of its module: an error
// either copy built must pass `instanceof` for the other copy's class, and an unmarked error must
// not. One process can load one source file as several modules (`ENVOY_API_ERROR_BRAND` in
// transport.ts). Each query string on a relative specifier loads a module of its own, as the
// host's loader does (a file: URL's query is dropped, so it would load this one), so `?a` and `?b`
// are two copies holding classes of their own.

type Copy = { readonly transport: typeof Transport; readonly dispatchHttp: typeof DispatchHttp };

/** Each class the module copies brand, as `copy` holds it, with an error that copy built. */
function branded(copy: Copy) {
  return {
    EnvoyApiError: {
      errorClass: copy.transport.EnvoyApiError,
      built: new copy.transport.EnvoyApiError({
        method: "POST",
        url: "http://listener/v1/messages/publish",
        status: 404,
        responseBody: JSON.stringify({ reason: "unclaimed" }),
      }),
    },
    EnvoySendUnconfirmedError: {
      errorClass: copy.transport.EnvoySendUnconfirmedError,
      built: new copy.transport.EnvoySendUnconfirmedError(
        "ses_target",
        "00000000-0000-4000-8000-000000000000",
        1,
        new Error("the request timed out")
      ),
    },
    DispatchWriteLandedError: {
      errorClass: copy.dispatchHttp.DispatchWriteLandedError,
      built: new copy.dispatchHttp.DispatchWriteLandedError(
        IDEMPOTENCY_KEY_COMMITTED,
        409,
        "POST",
        "https://dispatch/api/v1/messages"
      ),
    },
  };
}

type Branded = ReturnType<typeof branded>;
type BrandedClass = keyof Branded;
const CLASSES: BrandedClass[] = [
  "EnvoyApiError",
  "EnvoySendUnconfirmedError",
  "DispatchWriteLandedError",
];

let ofA: Branded;
let ofB: Branded;

beforeAll(async () => {
  // Dynamic, since only a specifier with a query string loads a copy of its own.
  const transport = "../transport.ts";
  const dispatchHttp = "../dispatch-http.ts";
  ofA = branded({
    transport: await import(`${transport}?a`),
    dispatchHttp: await import(`${dispatchHttp}?a`),
  });
  ofB = branded({
    transport: await import(`${transport}?b`),
    dispatchHttp: await import(`${dispatchHttp}?b`),
  });
});

describe("an error one copy of its module built is an instance of every copy's class", () => {
  test.each(CLASSES)("the two copies hold two %s classes", (name) => {
    expect(ofA[name].errorClass).not.toBe(ofB[name].errorClass);
  });

  test.each(CLASSES)("each copy's %s is an instance of the other copy's class", (name) => {
    expect({
      aInB: ofA[name].built instanceof ofB[name].errorClass,
      bInA: ofB[name].built instanceof ofA[name].errorClass,
    }).toEqual({ aInB: true, bInA: true });
  });

  test.each(CLASSES)("a plain Error, or an object with only the name %s, is none", (name) => {
    for (const { errorClass } of [ofA[name], ofB[name]]) {
      expect({
        error: new Error(name) instanceof errorClass,
        named: Object.assign(new Error(name), { name }) instanceof errorClass,
        object: { name, message: name } instanceof errorClass,
      }).toEqual({ error: false, named: false, object: false });
    }
  });

  test("a subclass declared later keeps the ordinary prototype test", () => {
    class Refusal extends ofA.EnvoyApiError.errorClass {}
    const refusal = new Refusal({
      method: "GET",
      url: "http://listener/v1/roles/architect",
      status: 404,
      responseBody: "{}",
    });
    expect({
      ofItsOwnClass: refusal instanceof Refusal,
      ofEitherCopysClass:
        refusal instanceof ofA.EnvoyApiError.errorClass &&
        refusal instanceof ofB.EnvoyApiError.errorClass,
      aParentBuiltBySameCopy: ofA.EnvoyApiError.built instanceof Refusal,
      aParentBuiltByOtherCopy: ofB.EnvoyApiError.built instanceof Refusal,
    }).toEqual({
      ofItsOwnClass: true,
      ofEitherCopysClass: true,
      aParentBuiltBySameCopy: false,
      aParentBuiltByOtherCopy: false,
    });
  });
});
