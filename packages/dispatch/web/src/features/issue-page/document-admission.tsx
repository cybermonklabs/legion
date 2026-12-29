import { createContext, type ReactNode, useCallback, useContext, useState } from "react";

export type DocumentAdmissions = ReadonlyMap<string, boolean>;

export type ReportAdmission = (artifactId: string, readOnly: boolean) => void;

const NO_ADMISSIONS: DocumentAdmissions = new Map();

const AdmissionsContext = createContext<DocumentAdmissions>(NO_ADMISSIONS);

const ReportAdmissionContext = createContext<ReportAdmission>(() => {});

export function DocumentAdmissionProvider({ children }: { children: ReactNode }): ReactNode {
  const [admissions, setAdmissions] = useState<DocumentAdmissions>(NO_ADMISSIONS);
  const report = useCallback<ReportAdmission>(
    (artifactId, readOnly) =>
      setAdmissions((held) =>
        held.get(artifactId) === readOnly ? held : new Map(held).set(artifactId, readOnly)
      ),
    []
  );
  return (
    <ReportAdmissionContext.Provider value={report}>
      <AdmissionsContext.Provider value={admissions}>{children}</AdmissionsContext.Provider>
    </ReportAdmissionContext.Provider>
  );
}

export function useDocumentAdmissions(): DocumentAdmissions {
  return useContext(AdmissionsContext);
}

export function useReportAdmission(): ReportAdmission {
  return useContext(ReportAdmissionContext);
}
