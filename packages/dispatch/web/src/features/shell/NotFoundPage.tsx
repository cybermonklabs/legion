import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { PageRead } from "../../api/page-error";
import { useErrorControl } from "../../components/PageError";
import {
  primaryButtonBg,
  primaryButtonHoverBg,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { useDocumentTitle } from "./useDocumentTitle";

export function NotFoundPage({
  backTo = "/",
  backLabel = "Back to inbox",
  detail = "That link doesn't match a page in Dispatch.",
  reads = [],
  title = "Page not found",
}: {
  backLabel?: string;
  backTo?: string;
  detail?: string;
  reads?: readonly PageRead[];
  title?: string;
} = {}): ReactNode {
  useDocumentTitle("Not found · Dispatch");
  const back = useErrorControl(reads);
  return (
    <section>
      <h1 className="mb-2 text-2xl font-semibold">{title}</h1>
      <p className={textSecondaryOnCanvas}>{detail}</p>
      <Link
        className={`mt-4 inline-block rounded-lg px-3 py-2 text-sm font-medium ${primaryButtonBg} ${primaryButtonHoverBg}`}
        ref={back}
        to={backTo}
      >
        {backLabel}
      </Link>
    </section>
  );
}
