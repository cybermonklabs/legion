import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import {
  borderDefault,
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
} from "../theme/shell-classes";

export function PageTitle({
  children,
  className = "",
}: {
  readonly children: string;
  readonly className?: string;
}): ReactNode {
  return (
    <h1 className={`min-w-0 break-words text-xl font-semibold ${textPrimaryOnCanvas} ${className}`}>
      {children}
    </h1>
  );
}

export function PageHeader({
  back,
  children,
  title,
}: {
  readonly back?: { readonly to: string; readonly words: string };
  readonly children: ReactNode;
  readonly title: string;
}): ReactNode {
  return (
    <header className={`mb-4 border-b pb-4 ${borderDefault}`}>
      {back === undefined ? null : (
        <Link className={`text-sm ${linkText} ${linkHoverText}`} to={back.to}>
          ← {back.words}
        </Link>
      )}
      <PageTitle className={back === undefined ? undefined : "mt-1"}>{title}</PageTitle>
      {children}
    </header>
  );
}
