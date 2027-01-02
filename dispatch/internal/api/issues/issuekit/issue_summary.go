package issuekit

const SummaryLatestVersion = `(select max(v.number) from artifact_versions v where v.artifact_id = a.id)`
