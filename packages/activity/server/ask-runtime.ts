import { type AskDependencies, type Row, schemaReader, schemaSql } from "./ask";
import { gatewayModel } from "./model";
import hostCatalogSql from "./sql/ask/hosts.sql" with { type: "text" };
import type { Store } from "./store";

const dependencies = new WeakMap<Store, AskDependencies>();

export function askDependencies(store: Store): AskDependencies {
  const cached = dependencies.get(store);
  if (cached) return cached;
  const query: AskDependencies["query"] = (sql, limit, signal, parameters) =>
    store.query<Row>(sql === schemaSql ? "ask.schema" : "activity.select", sql, parameters, {
      limit,
      utcDates: sql !== schemaSql,
      signal,
    });
  let catalog: { names: string[]; expires: number } | undefined;
  const hosts: NonNullable<AskDependencies["hosts"]> = async (signal) => {
    if (catalog && catalog.expires > Date.now()) return catalog.names;
    const records = await store.query<{ host: string }>(
      "ask.hosts",
      hostCatalogSql,
      {},
      { limit: 1_001, signal }
    );
    if (records.length >= 1_001) throw new Error("The host catalog is incomplete.");
    const names = records.map(({ host }) => host);
    catalog = { names, expires: Date.now() + 5 * 60_000 };
    return names;
  };
  const deps = { query, schema: schemaReader(query), hosts, complete: gatewayModel() };
  dependencies.set(store, deps);
  return deps;
}
