import type { DocumentRead } from "./documents";
import { UnmodelledRequest } from "./endpoint";
import type { IssueDocument, World } from "./world";

export interface SpecDocuments {
  read(world: World, spec: IssueDocument): DocumentRead;
  text(world: World, spec: IssueDocument): string;
}

let held: SpecDocuments | undefined;

export function holdSpecDocuments(documents: SpecDocuments): void {
  held = documents;
}

export function specDocuments(): SpecDocuments {
  if (held === undefined) {
    throw new UnmodelledRequest("the fake holds no spec documents: documents.ts is not loaded");
  }
  return held;
}
