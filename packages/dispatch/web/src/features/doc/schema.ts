import manifest from "../../../../../envoy/internal/dispatch/pmdoc/schema/blocks.json";
import type { BlockSchema } from "../../api/types";
import { schemaCreatable } from "./schema-creatable";

/**
 * The document schema manifest this page was built with (`pmdoc/schema/blocks.json`, the file the
 * server of the same build embeds): the nodes, marks and typed blocks its editors build, and its
 * version. During a release two builds serve one deployment, so the server that answers the page
 * can be of the other build; the page reads no schema from it. The proof-editor checks the shape
 * when it builds an editor or the headless engine from it.
 */
export const compiledBlockSchema = manifest as unknown as BlockSchema;

/** R for the compiled manifest, independent of the server's boot creation mode. */
export const compiledSchemaCreatable = schemaCreatable(compiledBlockSchema);

interface EditorSchema {
  schema: BlockSchema;
  creatable: number;
}

const compiledEditorSchema: EditorSchema = {
  schema: compiledBlockSchema,
  creatable: compiledSchemaCreatable,
};
let stagedEditorSchema: EditorSchema | undefined;

/** The live editor uses the build's reader schema with just the deployment's creation limit. */
export function liveEditorSchema(): EditorSchema {
  const mode = document.head.querySelector<HTMLMetaElement>(
    'meta[name="dispatch-create-task-pull-request"]'
  )?.content;
  if (mode === "on") return compiledEditorSchema;
  stagedEditorSchema ??= stageTaskPullRequest();
  return stagedEditorSchema;
}

function stageTaskPullRequest(): EditorSchema {
  const { types, version } = compiledBlockSchema;
  const index = types.findIndex(({ name }) => name === "plan_task");
  const task = types[index];
  const pullRequest = task?.attributes.pull_request;
  if (
    task === undefined ||
    pullRequest === undefined ||
    (pullRequest.creatable_since ?? 1) > version
  ) {
    return compiledEditorSchema;
  }
  const stagedTypes = types.slice();
  stagedTypes[index] = {
    ...task,
    attributes: {
      ...task.attributes,
      pull_request: { ...pullRequest, creatable_since: version + 1 },
    },
  };
  const schema = { ...compiledBlockSchema, types: stagedTypes };
  return { schema, creatable: schemaCreatable(schema) };
}
