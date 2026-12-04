/**
 * The unit suite's network, enabled by the preload (`setup.ts`), which imports this module after
 * `register-dom.ts` and never before it.
 *
 * A unit test has no Dispatch, so every request it makes is answered by the fake server
 * (`fake-server.ts`, the one handler this network carries for every test), or it fails that test,
 * reads included: MSW resolves each request against that handler, and a request it does not
 * answer is recorded with its method and path and the request itself is errored. The preload
 * fails the test with what was recorded (`requestsThatReachedNetwork`), so a read the page
 * swallowed in a `catch` is reported all the same, and one a retry makes after the file's last
 * test is reported there too.
 *
 * Most of the suite answers a level above this one, at the api-client method
 * (`spyOn(api, "issue")`) or at the request identity `send-answers.ts` and `keyed-attempt.ts`
 * carry; MSW sits below both, so for those calls there is no request for it to see. What this
 * answers is what reaches `fetch` or `XMLHttpRequest`: the page's own reads and writes of the
 * routes a test did not spy.
 *
 * Both transports are answered. `fetch` carries every request but one; an upload goes through
 * `XMLHttpRequest` for its progress events (`api/client.ts`, `xhrUpload`), and happy-dom's
 * `XMLHttpRequest` does not go through `globalThis.fetch`, so the two are intercepted apart. The
 * `/web` interceptors are the ones that reach this runtime: the default export of each is the
 * node build, which intercepts neither `fetch` nor `XMLHttpRequest` here.
 */

import { FetchInterceptor } from "@mswjs/interceptors/fetch/web";
import { XMLHttpRequestInterceptor } from "@mswjs/interceptors/XMLHttpRequest/web";
import type { RequestHandler } from "msw";
import { defineNetwork, InterceptorSource } from "msw/experimental";
import { TEST_ORIGIN } from "./register-dom";

/** Every request a test let reach the network since the last report, each `<METHOD> <path>`. */
const reached: string[] = [];

/**
 * Every request that reached the network since this was last called, and forgets them: the
 * preload's `afterEach` fails the test with them, so a request still retrying after a file's last
 * test is reported rather than lost with the test runner's exit.
 */
export function requestsThatReachedNetwork(): string[] {
  return reached.splice(0);
}

/** A list route's page holding no row, as `/api/v2` answers one: its envelope at the route's
 *  default limit. A test's own Dispatch answers it where a read must see a list with no member. */
export const emptyPage = { items: [], limit: 50, offset: 0, total: 0 };

const network = defineNetwork({
  sources: [
    new InterceptorSource({
      // The `/web` interceptors and msw's `InterceptorSource` take their `Interceptor` base from
      // two of the package's type entries, the browser one and the node one, so TypeScript reports
      // a private-brand mismatch between classes that are one class at run time.
      interceptors: [
        new FetchInterceptor(),
        new XMLHttpRequestInterceptor(),
      ] as unknown as ConstructorParameters<typeof InterceptorSource>[0]["interceptors"],
    }),
  ],
  // The fake server, which `installFakeServer` puts in place as the preload loads it.
  handlers: [],
  context: { baseUrl: TEST_ORIGIN, quiet: true },
  // msw 3's `defaults.error()` only prints its message - it does not error the frame - and a frame
  // no handler resolved is performed for real, so the request is errored by throwing from here.
  onUnhandledFrame: ({ frame }) => {
    const { request } = frame.data as { request: Request };
    const named = `${request.method} ${new URL(request.url).pathname}`;
    reached.push(named);
    throw new Error(`a unit test's request reached the network, answered by nothing: ${named}`);
  },
});

// `enable()` may answer a promise (msw's `MaybePromise`): the preload's tests start once it settles.
await network.enable();

// No test replaces a transport: a test answers Dispatch through the fake server (`fake-server.ts`)
// and reads what was sent with `received()`, so a test that assigns `globalThis.fetch` or
// `globalThis.XMLHttpRequest`, or spies on either, fails at that line. Each is held as the
// interceptors left it, on a getter with no setter that cannot be redefined: an assignment throws
// ("Attempted to assign to readonly property"), and Bun's `spyOn` refuses an accessor
// ("spyOn(target, prop) does not support accessor properties yet"). A data property that is
// neither writable nor configurable would stop the assignment alone: Bun 1.4.4's `spyOn` writes
// its mock over such a property's value all the same (measured, and restores it on
// `mockRestore`). The interceptors are installed above, before the getters, so every request a
// page makes still goes through them.
for (const transport of ["fetch", "XMLHttpRequest"] as const) {
  const intercepted = globalThis[transport];
  Object.defineProperty(globalThis, transport, {
    configurable: false,
    enumerable: true,
    get: () => intercepted,
  });
}

/** Puts the fake server (`fake-server.ts`) in place as the network's one handler, which every
 *  test keeps: what a test serves, the fake server itself forgets after it. */
export function installFakeServer(server: RequestHandler): void {
  network.resetHandlers(server);
}
