import { expect, test } from "bun:test";
import {
  databaseUrlRefusal,
  holdConnectionsToTheUrl,
  otherRunRefusal,
} from "./local-instance-support";

test.each([
  "postgres://postgres:secret@127.0.0.1:5432/dispatch?sslmode=disable",
  "postgresql://LOCALHOST/dispatch?",
  "postgres://[::1]:5432/dispatch",
  "postgres://%2Fvar%2Frun%2Fpostgresql/dispatch",
  "postgres://user@/dispatch?host=%2Ftmp%2Fstack&port=5433&sslmode=disable",
  "postgres://db.example.com/dispatch?host=localhost",
  "postgres://127.0.0.1/?user=postgres&password=dispatch&dbname=dispatch&connect_timeout=5",
  "postgres://localhost/dispatch?options=-csearch_path%3Dpublic&client_encoding=UTF8&target_session_attrs=any&channel_binding=prefer&sslrootcert=/ca&sslcert=/cert&sslkey=/key",
])("a command that truncates its database takes %s", (url) => {
  expect(databaseUrlRefusal(url)).toBeUndefined();
});

test.each([
  ["", "not a postgres:// or postgresql:// URL"],
  ["postgres://user:hidden@db.example.com/dispatch", "it names another host"],
  ["postgres://localhost/dispatch?host=localhost&host=db.example.com", "it names another host"],
  ["postgres://localhost/dispatch?host =db.example.com", "it names another host"],
  ["postgres://localhost/dispatch?%68ost=db.example.com", "it names another host"],
  ["postgres://localhost,db.example.com/dispatch", "more than one host"],
  ["postgres://localhost/dispatch?hostaddr=203.0.113.5", "a key other than host, port"],
  ["postgres://localhost/dispatch?service=production", "a key other than host, port"],
  ["postgres:///dispatch", "no host"],
])("it refuses %s and prints no part of it", (url, reason) => {
  const refusal = databaseUrlRefusal(url);
  expect(refusal).toContain(reason);
  expect(refusal).not.toMatch(/hidden|example|203|production/);
});

test.each([
  ["DISPATCH_E2E_STACKS", '[{"DATABASE_URL":"postgres://db.example.com/dispatch"}]'],
  ["PLAYWRIGHT_BASE_URL", "https://dispatch.example.com"],
])("it refuses to start while %s names another run's database", (variable, value) => {
  expect(otherRunRefusal({ [variable]: value })).toContain(`unset ${variable}`);
  expect(otherRunRefusal({ [variable]: "" })).toBeUndefined();
});

test("no variable that moves a connection away from the URL's address is left", () => {
  const env: NodeJS.ProcessEnv = {
    DISPATCH_E2E_PG_RELAY_PORT: "6433",
    PGHOSTADDR: "203.0.113.5",
    PGPORT: "6433",
    PGSERVICE: "production",
    PGSERVICEFILE: "/services.conf",
    PGUSER: "dispatch",
  };
  holdConnectionsToTheUrl(env);
  expect(env).toEqual({ PGPORT: "6433", PGUSER: "dispatch" });

  const unset: NodeJS.ProcessEnv = {};
  holdConnectionsToTheUrl(unset);
  expect(unset).toEqual({ PGPORT: "5432" });
});
