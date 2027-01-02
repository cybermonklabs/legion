const started: Promise<unknown>[] = [];
let attempts = 0;
let tracking = false;

export function trackFetch(): void {
  if (tracking) return;
  tracking = true;
  globalThis.fetch = new Proxy(globalThis.fetch, {
    apply(send, receiver, args) {
      attempts += 1;
      const response: Promise<Response> = Reflect.apply(send, receiver, args);
      started.push(response);
      return response;
    },
  });
}

export async function settledFetchAttempts(): Promise<number> {
  if (!tracking) throw new Error("trackFetch() must run before the command it counts");
  while (started.length > 0) await Promise.allSettled(started.splice(0));
  const counted = attempts;
  attempts = 0;
  return counted;
}
