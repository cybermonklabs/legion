import { expect, test } from "bun:test";
import { z } from "zod";
import { dispatchToolSchema, dispatchToolSpecs } from "../src/dispatch-tools";
import { zodSchemaApi } from "../src/tool-schema";
import { renderDispatchTools } from "./gen-go-tools";

test("Go tool input schemas match Dispatch tool arguments", () => {
  const files = renderDispatchTools();
  for (const spec of dispatchToolSpecs) {
    const generated = files[`dispatch_tool_${spec.name}_generated.go`];
    const literal = generated?.match(/InputSchema: json\.RawMessage\((".*")\),/)?.[1];
    expect(literal, spec.name).toBeDefined();
    expect(JSON.parse(JSON.parse(literal!)), spec.name).toEqual(
      z.toJSONSchema(dispatchToolSchema(spec, zodSchemaApi(z)))
    );
  }
});
