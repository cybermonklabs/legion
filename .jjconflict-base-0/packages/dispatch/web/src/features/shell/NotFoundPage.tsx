import { ButtonLink } from "@legion/design/ui";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { textSecondaryOnCanvas } from "../../theme/shell-classes";
import { useDocumentTitle } from "./useDocumentTitle";

export function NotFoundPage({
  backTo = "/",
  backLabel = "Back to inbox",
  detail = "That link doesn't match a page in Dispatch.",
  title = "Page not found",
}: {
  backLabel?: string;
  backTo?: string;
  detail?: string;
  title?: string;
} = {}): ReactNode {
  useDocumentTitle("Not found · Dispatch");
  return (
    <section>
      <h1 className="mb-2 text-xl font-semibold">{title}</h1>
      <p className={textSecondaryOnCanvas}>{detail}</p>
      <div className="mt-4 flex">
        <ButtonLink render={<Link to={backTo} />} variant="primary">
          {backLabel}
        </ButtonLink>
      </div>
    </section>
  );
}
