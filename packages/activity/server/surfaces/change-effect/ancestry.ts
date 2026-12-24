export type Containment = "contains" | "lacks" | "unknown";

export interface Ancestry {
  classify(
    repository: string,
    change: string,
    heads: readonly string[],
    signal: AbortSignal
  ): Promise<Map<string, Containment>>;
}

type Fetch = (url: string, init: RequestInit) => Promise<Response>;

type Options = {
  token: () => Promise<string | null>;
  fetch?: Fetch;
  now?: () => number;
  waitMs?: number;
  concurrency?: number;
  maxHeads?: number;
  maxCached?: number;
  reserve?: number;
};

type Job = { key: string; repository: string; change: string; head: string; done: () => void };

const sha = /^[0-9a-f]{40}$/;

// Containment between two commits never changes, so each answer is fetched once per process
// and later requests read it from memory. GitHub's REST budget is shared by every session of
// the installation: at most four calls run at once, and fetching pauses while fewer than
// `reserve` calls remain in the hour. A request waits at most `waitMs` for answers; the rest
// keep loading for the next request.
export function createAncestry({
  token,
  fetch = globalThis.fetch,
  now = Date.now,
  waitMs = 2_000,
  concurrency = 4,
  maxHeads = 2_000,
  maxCached = 200_000,
  reserve = 5_000,
}: Options): Ancestry {
  const known = new Map<string, "contains" | "lacks">();
  const pending = new Map<string, Promise<void>>();
  const queue: Job[] = [];
  let running = 0;
  let pausedUntil = 0;

  async function compare({ repository, change, head }: Job) {
    if (now() < pausedUntil) return undefined;
    const credential = await token();
    if (!credential) return undefined;
    const response = await fetch(
      `https://api.github.com/repos/${repository}/compare/${change}...${head}?per_page=1`,
      {
        headers: {
          Accept: "application/vnd.github+json",
          Authorization: `Bearer ${credential}`,
          "X-GitHub-Api-Version": "2022-11-28",
        },
        signal: AbortSignal.timeout(15_000),
      }
    );
    const remaining = Number(response.headers.get("x-ratelimit-remaining") ?? Number.NaN);
    const reset = Number(response.headers.get("x-ratelimit-reset") ?? Number.NaN) * 1000;
    if (response.status === 403 || response.status === 429 || remaining < reserve) {
      pausedUntil = reset > now() ? reset : now() + 60_000;
    }
    if (!response.ok) return undefined;
    const { status } = (await response.json()) as { status?: unknown };
    if (status === "ahead" || status === "identical") return "contains";
    if (status === "behind" || status === "diverged") return "lacks";
    return undefined;
  }

  function drain() {
    while (running < concurrency) {
      const job = queue.shift();
      if (!job) return;
      running++;
      void compare(job)
        .then(
          (answer) => {
            if (!answer) return;
            if (known.size >= maxCached) known.delete(known.keys().next().value ?? "");
            known.set(job.key, answer);
          },
          () => undefined
        )
        .finally(() => {
          running--;
          pending.delete(job.key);
          job.done();
          drain();
        });
    }
  }

  return {
    async classify(repository, change, heads, signal) {
      const distinct = [...new Set(heads)];
      const waits: Promise<void>[] = [];
      if (sha.test(change)) {
        for (const head of distinct.slice(0, maxHeads)) {
          const key = `${repository}\n${change}\n${head}`;
          if (!sha.test(head) || head === change || known.has(key)) continue;
          const loading = pending.get(key);
          if (loading) {
            waits.push(loading);
            continue;
          }
          const { promise, resolve } = Promise.withResolvers<void>();
          pending.set(key, promise);
          queue.push({ key, repository, change, head, done: resolve });
          waits.push(promise);
        }
      }
      drain();
      if (waits.length > 0 && !signal.aborted) {
        const timeout = Promise.withResolvers<void>();
        const timer = setTimeout(timeout.resolve, waitMs);
        signal.addEventListener("abort", () => timeout.resolve(), { once: true });
        await Promise.race([Promise.all(waits), timeout.promise]);
        clearTimeout(timer);
      }
      return new Map(
        distinct.map((head): [string, Containment] => [
          head,
          head === change && sha.test(head)
            ? "contains"
            : (known.get(`${repository}\n${change}\n${head}`) ?? "unknown"),
        ])
      );
    },
  };
}
