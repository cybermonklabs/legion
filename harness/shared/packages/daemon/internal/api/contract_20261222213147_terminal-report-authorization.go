package api

// 20261222213147 terminal-report-authorization: Activity, secret turn outcomes, and owed
// requests require the last launch's secret before they reveal whether a claim retired or failed.
const terminalReportAuthorizationContract = 20261222213147

func init() {
	registerEntry(contractEntry{id: terminalReportAuthorizationContract, slug: "terminal-report-authorization"})
}
