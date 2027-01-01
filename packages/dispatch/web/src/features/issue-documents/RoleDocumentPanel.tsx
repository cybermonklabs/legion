import { type ReactNode, useState } from "react";

import type { Artifact } from "../../api/types";
import { ArtifactDocument } from "../artifacts/ArtifactDocument";
import type { ProofDocumentProps } from "../doc/ProofDocument";
import type { RoleDocumentTabProps } from "../issue-page/role-document-tab";
import { KeptView } from "../shell/KeptPanel";
import { PANEL_CONTENT } from "./panel-content";

export function RoleDocumentPanel({
  Tab,
  activated,
  active,
  artifact,
  children,
  isClosed,
  issueKey,
  onEditorHandle,
  onVersionChange,
  tab,
  waits = false,
}: {
  // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's standing results do not change
  Tab: (props: RoleDocumentTabProps) => ReactNode;
  activated: boolean;
  active: boolean;
  artifact: Artifact | undefined;
  children?: ReactNode;
  isClosed: boolean;
  issueKey: string;
  onEditorHandle?: ProofDocumentProps["onEditorHandle"];
  onVersionChange: (artifact: Artifact, version: number | null) => void;
  tab: "verification" | "plan";
  waits?: boolean;
}): ReactNode {
  const [documentHasWords, setDocumentHasWords] = useState<boolean | undefined>(undefined);
  return (
    <KeptView className="space-y-6" id={`issue-${tab}-panel`} shown={active && !waits}>
      {children}
      {activated ? (
        <Tab
          active={active}
          artifact={artifact}
          documentHasWords={waits ? undefined : documentHasWords}
          issueKey={issueKey}
        >
          {artifact === undefined ? null : (
            <ArtifactDocument
              artifact={artifact}
              firstTextTiming={PANEL_CONTENT}
              onEditorHandle={onEditorHandle}
              onFirstText={setDocumentHasWords}
              isClosed={isClosed}
              owner={{ key: issueKey, kind: "issue" }}
              onVersionChange={(version) => onVersionChange(artifact, version)}
              showDiff={false}
              version={undefined}
            />
          )}
        </Tab>
      ) : null}
    </KeptView>
  );
}
