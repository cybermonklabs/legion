import type { Page } from "@playwright/test";
import { conversationCases } from "./conversation";
import { criteriaCases } from "./criteria";
import { decisionNodeCases } from "./decision-nodes";
import { decisionCases } from "./decisions";
import { documentCases } from "./documents";
import { frameCases } from "./frame";
import { graphCases } from "./graph";
import { graphEditingCases } from "./graph-editing";
import { lensCases } from "./lenses";
import { marginThreadCases } from "./margin-threads";
import { nodeEditorCases } from "./node-editor";
import { nodeStateCases } from "./node-states";
import { outlineFoldCases } from "./outline-folds";
import { outlineReadCases } from "./outline-reads";
import { planCases } from "./plan";
import { readonlyCases } from "./readonly";
import { renderCases } from "./render";
import type {
  CapabilityEvidence,
  FixtureName,
  ScenarioFixture,
  ScenarioSource,
} from "./scenario-types";
import { specCases } from "./spec";
import { verificationCases } from "./verification";

export * from "./conversation";
export * from "./criteria";
export * from "./decision-nodes";
export * from "./decisions";
export * from "./documents";
export * from "./frame";
export * from "./graph";
export * from "./graph-editing";
export * from "./lenses";
export * from "./margin-threads";
export * from "./node-editor";
export * from "./node-states";
export * from "./outline-folds";
export * from "./outline-reads";
export * from "./page";
export * from "./plan";
export * from "./readonly";
export * from "./render";
export * from "./scenario-types";
export * from "./spec";
export * from "./verification";

export const scenarioGroups = [
  {
    code: "RO",
    title:
      "Document-mode view nodes stay read-only without a document-editor fallback @tabs-redesign",
    cases: readonlyCases,
  },
  {
    code: "CV",
    title: "Conversation shows exchanges and their produced items @tabs-redesign",
    cases: conversationCases,
  },
  {
    code: "SP",
    title: "Spec shows a statement with its shaping decision @tabs-redesign",
    cases: specCases,
  },
  {
    code: "VT",
    title: "Verification nests requirements checks and results @tabs-redesign",
    cases: verificationCases,
  },
  {
    code: "DI",
    title: "Decisions shows coherent shared decision items @tabs-redesign",
    cases: decisionCases,
  },
  {
    code: "PL",
    title: "Plan shows recorded work dependencies and timing @tabs-redesign",
    cases: planCases,
  },
  {
    code: "GV",
    title: "Graph shows the whole graph rather than a second Conversation @tabs-redesign",
    cases: graphCases,
  },
  {
    code: "DV",
    title: "Documents lists opens edits and groups actual documents @tabs-redesign",
    cases: documentCases,
  },
  {
    code: "LI",
    title: "Lenses findings risks and constraints read where they apply @tabs-redesign",
    cases: lensCases,
  },
  {
    code: "CR",
    title: "Criteria readings and child checks read where they apply @tabs-redesign",
    cases: criteriaCases,
  },
  {
    code: "OR",
    title: "Each outline draws the server's nodes in the server's order in pages @tabs-redesign",
    cases: outlineReadCases,
  },
  {
    code: "OF",
    title: "Rows open unfolded and the reader moves through them @tabs-redesign",
    cases: outlineFoldCases,
  },
  {
    code: "NS",
    title: "Proposed overtaken and reserved nodes read as what they are @tabs-redesign",
    cases: nodeStateCases,
  },
  {
    code: "DN",
    title: "Decisions come from decision nodes and each one stands once @tabs-redesign",
    cases: decisionNodeCases,
  },
  {
    code: "GE",
    title: "Graph edits the structure of a node-mode issue @tabs-redesign",
    cases: graphEditingCases,
  },
  {
    code: "MT",
    title: "A comment on text stands beside the text it quotes @tabs-redesign",
    cases: marginThreadCases,
  },
  {
    code: "NE",
    title: "An in-place editor holds and writes one node @tabs-redesign",
    cases: nodeEditorCases,
  },
  {
    code: "BF",
    title: "Views and Contents use their allocated body frame @tabs-redesign",
    cases: frameCases,
  },
  {
    code: "PR",
    title: "All redesigned views retain the shared sliced render @tabs-redesign",
    cases: renderCases,
  },
] as const;

/** The copied-preview driver supplies mapped canonical records, never frontend tree objects. */
export interface ScenarioManifest {
  mode?: ScenarioSource["mode"];
  fixtures: Record<FixtureName, ScenarioFixture>;
  capabilities: Readonly<Partial<Record<number, CapabilityEvidence>>>;
}

export function manifestSource(
  page: Page,
  manifest: ScenarioManifest,
  surface: ScenarioSource["surface"],
  record: ScenarioSource["record"]
): ScenarioSource {
  return {
    mode: manifest.mode ?? "production",
    surface,
    capabilities: manifest.capabilities,
    record,
    async load(name) {
      return manifest.fixtures[name];
    },
    async request<T>(method: string, path: string, body?: object): Promise<T> {
      const response = await page.request.fetch(path, {
        method,
        data: body,
        headers: { Origin: new URL(page.url()).origin },
      });
      if (!response.ok())
        throw new Error(`${method} ${path}: ${response.status()} ${await response.text()}`);
      return (response.status() === 204 ? undefined : await response.json()) as T;
    },
  };
}
