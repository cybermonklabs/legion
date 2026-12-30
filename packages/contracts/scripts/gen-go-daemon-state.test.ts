import { expect, test } from "bun:test";
import { resolve } from "node:path";
import { selectDaemonStateSchema } from "./gen-go-daemon-state";

type Schema = { [key: string]: unknown };

async function producerSchemas(): Promise<Record<string, Schema>> {
  const documents: Record<string, Schema> = {};
  for (const name of ["state", "observed-state", "state-message"]) {
    documents[name] = (await Bun.file(
      resolve(import.meta.dir, `../schemas/daemon-state/${name}.schema.json`)
    ).json()) as Schema;
  }
  return documents;
}

function selectedProperty(documents: Record<string, Schema>, document: string, path: string[]) {
  const resolveRef = (schema: Schema): Schema => {
    for (;;) {
      if (typeof schema.$ref === "string") {
        const [file, fragment = ""] = schema.$ref.split("#");
        const owner = file ? file.replace(/^.*\//, "").replace(/\.schema\.json$/, "") : document;
        let target: unknown = documents[owner];
        for (const key of fragment.split("/").slice(1)) {
          target = (target as Schema | undefined)?.[key.replace(/~1/g, "/").replace(/~0/g, "~")];
        }
        if (target === undefined) throw new Error(`unresolved ${schema.$ref}`);
        schema = target as Schema;
        continue;
      }
      if (
        schema.properties !== undefined ||
        schema.items !== undefined ||
        schema.additionalProperties !== undefined
      ) {
        return schema;
      }
      const alternatives = (schema.anyOf ?? schema.oneOf ?? schema.allOf) as Schema[] | undefined;
      const candidate = alternatives?.find((branch) => branch.type !== "null");
      if (candidate === undefined) return schema;
      schema = candidate;
    }
  };
  const root = documents[document];
  if (root === undefined) throw new Error(`missing producer schema ${document}`);
  let node: Schema = root;
  for (const key of path) {
    node = resolveRef(node);
    const next =
      key === "*"
        ? (node.additionalProperties as Schema)
        : key === "[]"
          ? (node.items as Schema)
          : (node.properties as Record<string, Schema> | undefined)?.[key];
    if (next === undefined) throw new Error(`producer schema has no ${document} ${path.join("/")}`);
    node = next;
  }
  return resolveRef(node);
}

for (const document of ["state", "observed-state"]) {
  for (const path of [
    ["issues", "*", "architect"],
    ["issues", "*", "workers", "*", "claim"],
  ]) {
    for (const mutation of ["missing", "retyped"]) {
      test(`the selection rejects ${mutation} ${document}/${path.join("/")}/inTurn`, async () => {
        const documents = await producerSchemas();
        const claim = selectedProperty(documents, document, path);
        const properties = claim.properties as Record<string, Schema>;
        if (mutation === "missing") delete properties.inTurn;
        else properties.inTurn = { type: "string" };
        expect(() => selectDaemonStateSchema(documents)).toThrow(
          mutation === "missing"
            ? /inTurn: missing selected producer path/
            : /inTurn: selected producer type changed: expected boolean, got string/
        );
      });
    }
  }
}

for (const document of ["state", "observed-state", "state-message"]) {
  for (const mutation of ["renamed", "retyped"]) {
    test(`the selection rejects a ${mutation} ${document} waitingOn/answeredAt`, async () => {
      const documents = await producerSchemas();
      const definitions = documents[document]?.definitions as Record<string, Schema>;
      const wait = definitions.RecordWaitingOnView?.properties as Record<string, Schema>;
      if (mutation === "renamed") {
        wait.answeredTime = wait.answeredAt as Schema;
        delete wait.answeredAt;
      } else wait.answeredAt = { type: "integer" };
      expect(() => selectDaemonStateSchema(documents)).toThrow(
        mutation === "renamed"
          ? new RegExp(
              `^${document}\\.schema\\.json.*/answeredAt: missing selected producer path at /answeredAt$`
            )
          : new RegExp(
              `^${document}\\.schema\\.json.*/answeredAt: selected producer type changed: expected string, got integer$`
            )
      );
    });
  }
}

test("the selection rejects a missing selected producer field", async () => {
  const documents = await producerSchemas();
  const issue = selectedProperty(documents, "state", ["issues", "*"]);
  delete (issue.properties as Record<string, Schema>).stepRole;
  expect(() => selectDaemonStateSchema(documents)).toThrow(/issues.*stepRole/s);
});

test("the selection rejects a retyped selected producer field", async () => {
  const documents = await producerSchemas();
  const message = selectedProperty(documents, "state-message", []);
  (message.properties as Record<string, Schema>).firstSeq = { type: "string" };
  expect(() => selectDaemonStateSchema(documents)).toThrow(
    /state-message\.schema\.json\/firstSeq: selected producer type changed: expected integer, got string/
  );
});

test("the selection rejects a retyped array element", async () => {
  const documents = await producerSchemas();
  const admission = selectedProperty(documents, "state", ["admission"]);
  (admission.properties as Record<string, Schema>).waiting = {
    type: "array",
    items: { type: "integer" },
  };
  expect(() => selectDaemonStateSchema(documents)).toThrow(
    /admission\/waiting\/\[\]: selected producer type changed: expected string, got integer/
  );
});

test("the selection rejects an unresolved producer reference", async () => {
  const documents = await producerSchemas();
  const events = selectedProperty(documents, "state-message", ["events"]);
  events.items = { $ref: "#/$defs/NoSuchDefinition" };
  expect(() => selectDaemonStateSchema(documents)).toThrow(/unresolved producer reference/);
});
