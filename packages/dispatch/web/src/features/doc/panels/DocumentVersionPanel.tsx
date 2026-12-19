import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { Artifact, Version } from "../../../api/types";
import type { MarginOwner } from "../../margin/useMarginItems";
import { buildIssuePath, buildProjectPath } from "../../refs/page-routes";
import { ChangeView } from "../ChangeView";
import { documentPlace } from "../document-define";
import { VersionView, type VersionViewProps } from "../VersionView";

export function DocumentVersionPanel({
  artifact,
  asks,
  highlight,
  isError = false,
  isPending,
  liveMarkdown,
  owner,
  servedAsk,
  showDiff,
  typedBlockNames,
  version,
  versionMarkdown,
  versions,
}: Pick<VersionViewProps, "asks" | "highlight" | "servedAsk" | "typedBlockNames" | "version"> & {
  artifact: Pick<
    Artifact,
    "id" | "issue_key" | "kind" | "name" | "primary" | "session_id" | "slug"
  >;
  isError?: boolean;
  isPending: boolean;
  liveMarkdown: string;
  owner: MarginOwner;
  showDiff: boolean;
  versionMarkdown: string | undefined;
  versions: readonly Pick<Version, "created_at" | "number">[];
}): ReactNode {
  if (isError) {
    const currentPath =
      owner.kind === "document"
        ? buildProjectPath({ kind: "document", project: owner.project, slug: owner.slug })
        : artifact.primary
          ? buildIssuePath({ key: owner.key, kind: "spec" })
          : buildIssuePath({ key: owner.key, kind: "artifact", slug: artifact.slug });
    return (
      <section aria-label={`Document version ${version}`} className="space-y-3">
        <p>
          No version {version} of {artifact.name}.
        </p>
        <Link to={currentPath}>View current version</Link>
      </section>
    );
  }
  if (isPending) return <p>Loading version…</p>;
  if (showDiff && versionMarkdown !== undefined) {
    // The exact characters a change swaps: the reading list's `change-view-diff`.
    return <ChangeView after={liveMarkdown} before={versionMarkdown} />;
  }
  return (
    <div data-testid="version-view">
      <VersionView
        artifactId={artifact.id}
        asks={asks}
        createdAt={versions.find((item) => item.number === version)?.created_at}
        definePlace={documentPlace(artifact)}
        highlight={highlight}
        issueKey={artifact.issue_key}
        owner={owner.kind === "document" ? owner : undefined}
        servedAsk={servedAsk}
        typedBlockNames={typedBlockNames}
        version={version}
      />
    </div>
  );
}
