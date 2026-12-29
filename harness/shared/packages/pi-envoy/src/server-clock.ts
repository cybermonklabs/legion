import type { EnvoyFetch } from "@legion/envoy-client/transport";

export class ServerClock {
  readonly #now: () => number;
  #offset: number | undefined;

  constructor(now: () => number) {
    this.#now = now;
  }

  observing(fetch: EnvoyFetch): EnvoyFetch {
    return async (input, init) => {
      const response = await fetch(input, init);
      this.observe(response.headers.get("date"));
      return response;
    };
  }

  observe(date: string | null): void {
    if (date === null) return;
    const server = Date.parse(date);
    if (Number.isNaN(server)) return;
    this.#offset = this.#now() - server;
  }

  offset(): number | undefined {
    return this.#offset;
  }
}
