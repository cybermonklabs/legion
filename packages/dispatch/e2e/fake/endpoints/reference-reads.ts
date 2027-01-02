import type { Result } from "../../../web/src/api/paths";
import { type Endpoint, getEndpoint, respond, UnmodelledRequest } from "../endpoint";

const PAGE_LIMIT = 256;

export function referenceReads(members: () => readonly Endpoint[]): Endpoint {
  return getEndpoint(
    "/api/v1/reference-reads",
    (world, ask) => {
      const reads = ask.query.getAll("read");
      if (reads.length === 0 || reads.length > PAGE_LIMIT) {
        throw new UnmodelledRequest(`expected 1 to ${PAGE_LIMIT} reads`);
      }
      const items = reads.map((read) => {
        const url = new URL(read, "http://fake.invalid");
        const answer = respond(members(), world, {
          body: null,
          headers: ask.headers,
          method: "GET",
          path: url.pathname,
          query: url.searchParams,
        });
        if ("unanswered" in answer) throw new UnmodelledRequest(`${read}: ${answer.unanswered}`);
        return { body: answer.body as Record<string, unknown>, read, status: answer.status };
      });
      const page: Result<"/api/v1/reference-reads", "get"> = {
        items,
        limit: PAGE_LIMIT,
        offset: 0,
        total: items.length,
      };
      return page;
    },
    ["read"]
  );
}
