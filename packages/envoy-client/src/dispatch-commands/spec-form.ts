import type { SpecFormRead } from "@legion/contracts";
import type { ApprovalRequestV2 } from "@legion/contracts/dispatch-api-v2";
import type { DispatchClient, DocumentArtifact } from "../dispatch-http";
import {
  type CommandContext,
  type DispatchToolResult,
  optionalBoolean,
  optionalNumber,
  optionalString,
} from "./context";
import { dispatchAnswered, refusalWithCode } from "./failures";

type TextCounts = Readonly<Record<string, number>> | null | undefined;

function counted(count: number, noun: string): string {
  return `${count} ${noun}${count === 1 ? "" : "s"}`;
}

function textCounts(texts: TextCounts): string {
  const of = (kind: string): number => texts?.[kind] ?? 0;
  return `${counted(of("statement"), "statement")}, ${counted(of("claim"), "claim")}, ${counted(of("purpose"), "purpose")} and ${counted(of("definition"), "definition")}`;
}

function readLine(texts: TextCounts, name: string, version: number): string {
  const read = Object.values(texts ?? {}).reduce((sum, count) => sum + count, 0);
  return read === 0
    ? `Dispatch found no text of The Spec in ${name} version ${version}, so it decided nothing about its form.`
    : `Dispatch read the form of ${textCounts(texts)}: no text breaks it.`;
}

function unreadLines(unread: readonly { readonly line: string }[] | null | undefined): string[] {
  return (unread ?? []).map(({ line }) => line);
}

export function approvalFormLines(result: ApprovalRequestV2, name: string): string[] {
  const form = result.spec_form;
  return form === undefined
    ? []
    : [readLine(form.texts, name, result.version), ...unreadLines(form.unread)];
}

function scopeLine(form: SpecFormRead): string {
  switch (form.scope) {
    case "no_root":
      return "This server names no root of The Spec, so Dispatch refuses no approval request for its form.";
    case "outside":
      return `${form.name} is not under a root of The Spec, so Dispatch refuses no approval request of it for its form.`;
    case "not_spec":
      return `${form.name} is not the spec or the Verification document of its issue, so Dispatch refuses no approval request of it for its form.`;
    case "root":
      return `${form.name} belongs to a root of The Spec, so Dispatch refuses no approval request of it for its form.`;
    default:
      return `${form.name} has the scope ${form.scope}, so Dispatch refuses no approval request of it for its form.`;
  }
}

function documentLines(form: SpecFormRead): string[] {
  const listed = form.finding_lines ?? [];
  const read = readLine(form.texts, form.name, form.version);
  const unread = unreadLines(form.unread);
  if (!form.in_scope) {
    return form.findings_total === 0
      ? [scopeLine(form), read, ...unread]
      : [scopeLine(form), "The findings below are for you to read.", ...listed, ...unread];
  }
  return form.findings_total === 0 ? [read, ...unread] : [...listed, ...unread];
}

function noVersionLine(name: string): string {
  return `${name} has no version yet, so Dispatch read no text in it.`;
}

function termsList(form: SpecFormRead): {
  readonly terms: NonNullable<SpecFormRead["terms"]>;
  readonly unread: NonNullable<SpecFormRead["unread"]>;
} {
  return { terms: form.terms ?? [], unread: form.unread ?? [] };
}

function termLines(form: SpecFormRead): string[] {
  if (form.root === null) {
    return [
      form.scope === "no_root"
        ? "This server names no root of The Spec, so it holds no list of terms."
        : `${form.name} is not under a root of The Spec, so it has no list of terms.`,
    ];
  }
  const { terms, unread } = termsList(form);
  const lines = unreadLines(unread);
  if (terms.length === 0) return [...lines, `The list of terms of ${form.root} holds no term.`];
  return [
    ...lines,
    `The list of terms of ${form.root} holds ${counted(terms.length, "term")}:`,
    ...terms.map(
      (term) =>
        `${term.term}: ${term.definition} (${term.document} version ${term.version} of ${term.issue})`
    ),
  ];
}

function playsSpecOrVerification(artifact: DocumentArtifact): boolean {
  if (artifact.kind !== "doc" || typeof artifact.issue_key !== "string") return false;
  return (
    artifact.primary ||
    artifact.role === "verification" ||
    ((artifact.role ?? "") === "" && artifact.slug === "verification-md")
  );
}

async function latestForm(
  client: DispatchClient,
  artifact: DocumentArtifact
): Promise<SpecFormRead | undefined> {
  try {
    return await client.specForm(artifact.id);
  } catch (error) {
    if (dispatchAnswered(error, 409) && error.code === "NO_VERSION") return undefined;
    throw refusalWithCode(error);
  }
}

async function coveredForms(
  client: DispatchClient,
  artifacts: readonly DocumentArtifact[]
): Promise<{ readonly artifact: DocumentArtifact; readonly form: SpecFormRead | undefined }[]> {
  return Promise.all(
    artifacts
      .filter(playsSpecOrVerification)
      .map(async (artifact) => ({ artifact, form: await latestForm(client, artifact) }))
  );
}

async function issueForms(client: DispatchClient, issue: string): Promise<DispatchToolResult> {
  const read = await coveredForms(
    client,
    (await client.getIssue(issue, ["artifacts"])).artifacts ?? []
  );
  const lines = read.flatMap(({ artifact, form }) =>
    form === undefined
      ? [noVersionLine(artifact.name)]
      : [`${form.name} version ${form.version}:`, ...documentLines(form)]
  );
  return {
    text:
      read.length === 0
        ? `${issue} has no spec and no Verification document, so Dispatch read no document.`
        : lines.join("\n"),
    details: {
      issue,
      documents: read.flatMap(({ form }) =>
        form === undefined
          ? []
          : [
              {
                artifact: form.artifact_id,
                version: form.version,
                scope: form.scope,
                refuses_approval: form.refuses_approval,
                findings_total: form.findings_total,
              },
            ]
      ),
    },
  };
}

async function issueTerms(client: DispatchClient, issue: string): Promise<DispatchToolResult> {
  const artifacts = ((await client.getIssue(issue, ["artifacts"])).artifacts ?? []).filter(
    playsSpecOrVerification
  );
  const lines: string[] = [];
  for (const artifact of artifacts) {
    const form = await latestForm(client, artifact);
    if (form === undefined) {
      lines.push(noVersionLine(artifact.name));
      continue;
    }
    return {
      text: [...lines, ...termLines(form)].join("\n"),
      details: { issue, artifact: form.artifact_id, root: form.root, ...termsList(form) },
    };
  }
  return {
    text:
      artifacts.length === 0
        ? `${issue} has no spec and no Verification document, so Dispatch read no list of terms.`
        : lines.join("\n"),
    details: { issue, terms: [], unread: [] },
  };
}

async function rootForms(client: DispatchClient, root: string): Promise<DispatchToolResult> {
  const rootKey = (await client.getIssue(root, [])).key;
  const lines: string[] = [];
  const seen = new Set([rootKey]);
  let documents = 0;
  let findings = 0;
  const walk = async (parent: string, depth: number): Promise<void> => {
    const indent = "  ".repeat(depth);
    for (const child of await client.listAllIssues({ parent })) {
      if (seen.has(child.key)) continue;
      seen.add(child.key);
      const read = await coveredForms(client, await client.listIssueArtifacts(child.key));
      const totals: Record<string, number> = {};
      let issueFindings = 0;
      const documentRows = read.map(({ artifact, form }) => {
        if (form === undefined) return `${indent}  ${noVersionLine(artifact.name)}`;
        documents += 1;
        issueFindings += form.findings_total;
        for (const [kind, count] of Object.entries(form.texts ?? {})) {
          totals[kind] = (totals[kind] ?? 0) + count;
        }
        return `${indent}  ${form.name} version ${form.version} (scope ${form.scope}): ${textCounts(form.texts)}, with ${counted(form.findings_total, "finding")}.`;
      });
      findings += issueFindings;
      const issueLine = `${indent}${child.key} [${child.status}] ${child.title}`;
      lines.push(
        read.length === 0
          ? `${issueLine}: no spec and no Verification document.`
          : `${issueLine}: ${textCounts(totals)}, with ${counted(issueFindings, "finding")}.`,
        ...documentRows
      );
      await walk(child.key, depth + 1);
    }
  };
  await walk(rootKey, 0);
  const issues = seen.size - 1;
  return {
    text:
      issues === 0
        ? `Dispatch found no issue under ${rootKey}, so it read no document.`
        : [
            ...lines,
            `Dispatch read ${counted(issues, "issue")} and ${counted(documents, "document")} under ${rootKey}.`,
          ].join("\n"),
    details: { root: rootKey, issues, documents, findings },
  };
}

export async function specFormCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, ownerArguments, documentOwner, resolveDocument } = context;
  const root = optionalString(args, "root");
  if (root !== undefined) return rootForms(client, root);
  const terms = optionalBoolean(args, "terms") === true;
  const artifactReference =
    optionalString(args, "artifact") ??
    (ownerArguments.ref?.kind === "spec" || ownerArguments.ref?.kind === "artifact"
      ? ownerArguments.ref.id
      : undefined);
  const owner = documentOwner();
  if (artifactReference === undefined && owner.kind === "issue") {
    return terms ? issueTerms(client, owner.issue) : issueForms(client, owner.issue);
  }
  const resolved = await resolveDocument(owner, artifactReference);
  const version = optionalNumber(args, "version") ?? ownerArguments.ref?.version;
  let form: SpecFormRead;
  try {
    form = await client.specForm(resolved.artifact.id, version);
  } catch (error) {
    throw refusalWithCode(error);
  }
  const documentOwnerDetails =
    resolved.owner.kind === "project"
      ? { project: resolved.owner.project }
      : { issue: resolved.issue?.key };
  if (terms) {
    return {
      text: termLines(form).join("\n"),
      details: {
        ...documentOwnerDetails,
        artifact: form.artifact_id,
        version: form.version,
        root: form.root,
        ...termsList(form),
      },
    };
  }
  return {
    text: documentLines(form).join("\n"),
    details: {
      ...documentOwnerDetails,
      artifact: form.artifact_id,
      version: form.version,
      scope: form.scope,
      refuses_approval: form.refuses_approval,
      findings_total: form.findings_total,
    },
  };
}
