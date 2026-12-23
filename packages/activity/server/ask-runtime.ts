import { type AskDependencies, type Row, schemaReader, schemaSql } from "./ask";
import { gatewayModel } from "./model";
import type { Store } from "./store";

const dependencies = new WeakMap<Store, AskDependencies>();

export function askDependencies(store: Store): AskDependencies {
  const cached = dependencies.get(store);
  if (cached) return cached;
  const query: AskDependencies["query"] = (sql, limit, signal, parameters) =>
    store.query<Row>(sql === schemaSql ? "ask.schema" : "activity.select", sql, parameters, {
      limit,
      signal,
    });
  const deps = { query, schema: schemaReader(query), complete: gatewayModel() };
  dependencies.set(store, deps);
  return deps;
}
