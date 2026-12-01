import type { ReactNode } from "react";

import { artifactVersionPath } from "../../api/client";
import { linkHoverText, linkText } from "../../theme/shell-classes";

const DOWNLOAD_LINK = `inline-flex min-h-11 items-center font-medium underline ${linkText} ${linkHoverText}`;

/** The link that downloads version `version` of the artifact `artifactId`, as the bytes it was
 *  stored with. `className` is the surface's own look for it, where it has one. */
export function DownloadVersionLink({
  artifactId,
  className = DOWNLOAD_LINK,
  version,
}: {
  artifactId: string;
  className?: string;
  version: number;
}): ReactNode {
  return (
    <a
      className={className}
      download=""
      href={artifactVersionPath(artifactId, version, { download: true })}
    >
      Download version {version}
    </a>
  );
}
