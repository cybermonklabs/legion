import { PaletteScope, TooltipsOff } from "@legion/design/ui";
import { createContext, type ReactNode, useContext } from "react";

type Words<Key extends string> = { readonly [key in Key]: string };

export interface PageWords {
  readonly ANSWER_LINES: Words<
    | "loading_priorities"
    | "priorities_not_saved"
    | "priorities_unreadable"
    | "saving_components"
    | "saving_labels"
    | "saving_priorities"
  >;
  readonly AUTHOR_KIND_WORDS: Words<"agent">;
  readonly CONTROL_LABELS: Words<
    | "add"
    | "add_label"
    | "add_priority"
    | "advances_inherited"
    | "approval_document_criteria"
    | "approval_document_decisions"
    | "approval_document_spec"
    | "approval_latest"
    | "approval_request_changes_to"
    | "approval_version_of"
    | "cancel"
    | "close"
    | "components_inherited_from"
    | "components_none"
    | "components_not_attached"
    | "components_retired"
    | "components_set"
    | "control_name_of"
    | "control_name_to"
    | "external_link_unsafe"
    | "github_checks"
    | "no_repository"
    | "none"
    | "not_requested"
    | "not_running"
    | "priority_from"
    | "priority_to_advance"
    | "reply"
    | "repository_from"
    | "repository_from_project"
    | "repository_inherited"
    | "takeable"
    | "takeable_now"
    | "unassigned"
    | "unchecked"
    | "unknown_author"
    | "unnamed_author"
    | "unresponsive"
    | "unresponsive_since"
    | "version"
  >;
  readonly PROPERTY_LABELS: Words<"advances" | "claim" | "components" | "priority" | "repository">;
  readonly STATE_LINES: Words<"advances_at_cap" | "closed" | "github_unreadable">;
  readonly issueStatusWord: (token: string) => string;
  readonly pageChrome: Readonly<Record<string, string>>;
  readonly authorText: Readonly<Record<string, string>>;
}

export function withoutEllipsis(words: string): string {
  return words.replace(/\s*(?:…|\.{3})$/u, "");
}

const SurfaceContext = createContext<PageWords | null>(null);

export function PageWordsProvider({
  children,
  words,
}: {
  children: ReactNode;
  words: PageWords | null;
}): ReactNode {
  return (
    <SurfaceContext.Provider value={words}>
      <TooltipsOff off={words !== null}>{children}</TooltipsOff>
    </SurfaceContext.Provider>
  );
}

export function useTooltips(): boolean {
  return useContext(SurfaceContext) === null;
}

export function PagePalette({ children }: { readonly children: ReactNode }): ReactNode {
  return <PaletteScope name={useTooltips() ? null : "page"}>{children}</PaletteScope>;
}

export function usePageWords(): PageWords | null {
  return useContext(SurfaceContext);
}
