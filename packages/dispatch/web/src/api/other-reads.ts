import { hashKey, type Query, type QueryCache, type QueryKey } from "@tanstack/react-query";

function idOf(query: Query): unknown {
  const { data } = query.state;
  return typeof data === "object" && data !== null && "id" in data ? data.id : undefined;
}

function otherKeyOf(query: Query): QueryKey | undefined {
  const [kind, first, form, ...more] = query.queryKey;
  switch (kind) {
    case "artifact-ref":
      return ["artifact", idOf(query)];
    case "ask":
      return ["ask-thread", first];
    case "ask-thread":
      return ["ask", first];
    case "decisions":
      return form === undefined ? [kind, first, "spec-marks"] : [kind, first];
    case "issue":
      if (form === undefined) return [kind, first, "full"];
      return form === "full" && more.length === 0 ? [kind, first] : undefined;
    case "priorities": {
      const projects = query.queryKey.slice(2);
      if (first === "full") return [kind, "summary", ...projects];
      return first === "summary" ? [kind, "full", ...projects] : undefined;
    }
    default:
      return undefined;
  }
}

/**
 * The cached reads that ask Dispatch for the same item as `query` under another key. One page can
 * hold both, and a refusal of either says that the reader may no longer read the item.
 */
export function otherReadsOf(cache: QueryCache, query: Query): readonly Query[] {
  const { queryKey } = query;
  if (queryKey[0] === "artifact") {
    return queryKey.length === 2
      ? cache
          .findAll({ queryKey: ["artifact-ref"] })
          .filter((address) => idOf(address) === queryKey[1])
      : [];
  }
  const key = otherKeyOf(query);
  const other = key === undefined ? undefined : cache.get(hashKey(key));
  return other === undefined ? [] : [other];
}
