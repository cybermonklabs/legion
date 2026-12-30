import { Button } from "@legion/design/ui";
import { documentsWithUnsavedInput, onUnsavedInput } from "@legion/proof-editor/editing-session";
import { Component, type ErrorInfo, type ReactNode, useSyncExternalStore } from "react";

import {
  calloutDangerBorder,
  dangerText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { UnsavedInput } from "../doc/UnsavedInput";
import { UNSAVED_HOLD_WORDS, usePersonReload } from "./save-before-reload";

interface ErrorBoundaryProps {
  children: ReactNode;
  /** The id of the region it holds, which its error takes, so an address naming the region still
   *  finds it once the region has failed. */
  id?: string;
  resetKey?: string;
  region: string;
}

interface ErrorBoundaryState {
  message: string | undefined;
}

function EveryUnsavedInput(): ReactNode {
  const documents = useSyncExternalStore(onUnsavedInput, documentsWithUnsavedInput);
  return documents.map((artifactId) => <UnsavedInput artifactId={artifactId} key={artifactId} />);
}

function ReloadDispatch(): ReactNode {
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
      <div className="mt-3 flex">
        <Button onClick={reload.press} variant="link">
          Reload Dispatch
        </Button>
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
    if (message === undefined) {
      return this.props.children;
    }
    return (
      <section
        className={`rounded-xl border p-4 ${calloutDangerBorder}`}
        data-testid="error-boundary"
        id={this.props.id}
        role="alert"
      >
        <h2 className={`text-base font-semibold ${textPrimaryOnCanvas}`}>
          Something went wrong in {this.props.region}.
        </h2>
        <p className={`mt-2 text-sm ${textSecondaryOnCanvas}`}>
          The rest of Dispatch still works. Reloading usually clears it; if it comes back, the
          message below names the failure.
        </p>
        <p className={`mt-2 font-mono text-xs break-words ${dangerText}`}>{message}</p>
        <ReloadDispatch />
      </section>
    );
  }
}
