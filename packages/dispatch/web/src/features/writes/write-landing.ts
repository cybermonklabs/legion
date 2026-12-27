import type { Query, QueryClient } from "@tanstack/react-query";

import { REQUEST_DEADLINE_MS } from "../../api/client";
import { nextAnswer, readingLanding } from "../../api/query-client";

/**
 * The landing of a write: the reads that its callbacks return. The write is pending until each has
 * answered, but no longer than one request may take. Its press lasts until they have answered,
 * however late, since a late answer still takes away the control that was pressed.
 */
export class WriteLanding {
  readonly #unanswered = new Set<Query>();
  readonly #bound = Promise.withResolvers<void>();
  readonly #timer = setTimeout(() => {
    this.#past = true;
    this.#bound.resolve();
  }, REQUEST_DEADLINE_MS);
  #past = false;

  constructor(private readonly client: QueryClient) {}

  async through(callback: () => unknown): Promise<unknown> {
    return Promise.race([
      readingLanding(this.client, this.#unanswered, callback),
      this.#bound.promise,
    ]);
  }

  end(release: () => void): void {
    clearTimeout(this.#timer);
    if (!this.#past) {
      release();
      return;
    }
    const answers = [...this.#unanswered].map((read) => nextAnswer(this.client, read));
    void Promise.all(answers).then(release);
  }
}
