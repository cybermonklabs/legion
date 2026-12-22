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
  qualifiedNeeds: boolean;
}

const qualifiedNeedsSince = compiledBlockSchema.types.find(({ name }) => name === "plan_task")
  ?.attributes.needs?.issue_tree_creatable_since;

const compiledEditorSchema: EditorSchema = {
  schema: compiledBlockSchema,
  creatable: compiledSchemaCreatable,
  qualifiedNeeds:
    qualifiedNeedsSince !== undefined && qualifiedNeedsSince <= compiledBlockSchema.version,
};
const editorSchemas = new Map<number, EditorSchema>();

/** The live editor uses the build's reader schema with just the deployment's creation limit. */
export function liveEditorSchema(): EditorSchema {
  const stagePullRequest = creationMode("dispatch-create-task-pull-request") !== "on";
  const stageNeeds = creationMode("dispatch-create-task-qualified-needs") !== "on";
  if (!stagePullRequest && !stageNeeds) return compiledEditorSchema;
  const key = (stagePullRequest ? 1 : 0) | (stageNeeds ? 2 : 0);
  let editorSchema = editorSchemas.get(key);
  if (editorSchema === undefined) {
    editorSchema = stageTaskAttributes(stagePullRequest, stageNeeds);
    editorSchemas.set(key, editorSchema);
  }
  return editorSchema;
}

function creationMode(name: string): string | undefined {
  return document.head.querySelector<HTMLMetaElement>(`meta[name="${name}"]`)?.content;
}
function stageTaskAttributes(stagePullRequest: boolean, stageNeeds: boolean): EditorSchema {
  const { types, version } = compiledBlockSchema;
  const index = types.findIndex(({ name }) => name === "plan_task");
  const task = types[index];
  if (task === undefined) return compiledEditorSchema;
  const attributes = { ...task.attributes };
  const pullRequest = attributes.pull_request;
  if (
    stagePullRequest &&
    pullRequest !== undefined &&
    (pullRequest.creatable_since ?? 1) <= version
  ) {
    attributes.pull_request = { ...pullRequest, creatable_since: version + 1 };
  }
  const needs = attributes.needs;
  const since = needs?.issue_tree_creatable_since;
  if (stageNeeds && needs !== undefined && since !== undefined && since <= version) {
    attributes.needs = { ...needs, issue_tree_creatable_since: version + 1 };
  }
  const stagedTypes = types.slice();
  stagedTypes[index] = { ...task, attributes };
  const schema = { ...compiledBlockSchema, types: stagedTypes };
  return {
    schema,
    creatable: schemaCreatable(schema),
    qualifiedNeeds: !stageNeeds && compiledEditorSchema.qualifiedNeeds,
  };
}
