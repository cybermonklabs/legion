import { Button } from "@legion/design/ui";
import { documentsWithUnsavedInput, onUnsavedInput } from "@legion/proof-editor/editing-session";
import { Component, type ErrorInfo, type ReactNode, useSyncExternalStore } from "react";
import { createPortal } from "react-dom";

import { FOOT_COMPOSER_FRAME_BOUND } from "../../hooks/useFootInset";
import {
  calloutDangerBorder,
  dangerText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { UnsavedInput } from "../doc/UnsavedInput";
import { DismissNotice, FootNotice } from "./FootNotice";
import { UNSAVED_HOLD_WORDS, usePersonReload } from "./save-before-reload";

interface ErrorBoundaryProps {
  children: ReactNode;
  id?: string;
  onDismiss?: (() => void) | undefined;
  resetKey?: unknown;
  region: string;
}

interface ErrorBoundaryState {
  message: string | undefined;
}

function EveryUnsavedInput(): ReactNode {
  const documents = useSyncExternalStore(onUnsavedInput, documentsWithUnsavedInput);
  return documents.map((artifactId) => <UnsavedInput artifactId={artifactId} key={artifactId} />);
}

function ReloadDispatch({ children }: { children?: ReactNode }): ReactNode {
  const reload = usePersonReload();
  return (
    <>
      {reload.held ? (
        <>
          <p className={`mt-2 text-sm ${dangerText}`} role="status">
            {UNSAVED_HOLD_WORDS}
          </p>
          <div className="mt-2">
            <EveryUnsavedInput />
          </div>
        </>
      ) : null}
      <div className="mt-3 flex items-center gap-2">
        <Button onClick={reload.press} variant="link">
          Reload Dispatch
        </Button>
        {children}
      </div>
    </>
  );
}

export class ErrorBoundary extends Component<ErrorBoundaryProps, ErrorBoundaryState> {
  state: ErrorBoundaryState = { message: undefined };

  static getDerivedStateFromError(error: unknown): ErrorBoundaryState {
    return { message: error instanceof Error ? error.message : String(error) };
  }

  componentDidCatch(error: unknown, info: ErrorInfo): void {
    console.error(`Dispatch: ${this.props.region} failed to render`, error, info.componentStack);
  }

  componentDidUpdate(previous: ErrorBoundaryProps): void {
    if (previous.resetKey !== this.props.resetKey && this.state.message !== undefined) {
      this.setState({ message: undefined });
    }
  }

  render(): ReactNode {
    const { message } = this.state;
    const { children, id, onDismiss, region } = this.props;
    if (message === undefined) {
      return children;
    }
    const words = (
      <>
        <h2 className={`text-sm font-semibold ${textPrimaryOnCanvas}`}>
          Something went wrong in {region}.
        </h2>
        <p className={`mt-2 text-sm ${textSecondaryOnCanvas}`}>
          The rest of Dispatch still works. Reloading usually clears it; if it comes back, the
          message below names the failure.
        </p>
        <p className={`mt-2 font-mono text-xs break-words ${dangerText}`}>{message}</p>
      </>
    );
    if (onDismiss === undefined) {
      return (
        <section
          className={`rounded-lg border p-4 ${calloutDangerBorder}`}
          data-testid="error-boundary"
          id={id}
          role="alert"
        >
          {words}
          <ReloadDispatch />
        </section>
      );
    }
    return createPortal(
      <div aria-live="off" className="contents">
        <FootNotice
          className={`${FOOT_COMPOSER_FRAME_BOUND} ${calloutDangerBorder}`}
          data-testid="error-boundary"
          layer="failure"
          role="alert"
          tabIndex={-1}
        >
          {words}
          <ReloadDispatch>
            <DismissNotice onDismiss={onDismiss} />
          </ReloadDispatch>
        </FootNotice>
      </div>,
      document.body
    );
  }
}
