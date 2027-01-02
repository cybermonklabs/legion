//go:build testhooks

package apitest

var _ = AddRows(GetWriteDrives, "GetWriteDrives", map[string]RowDrive{
	AgentTaskReadRow: {
		Target:    "/api/internal/agents/$taskSession/task",
		Statement: StatementOf(`\bupdate\s+workflow_launch_task_texts\s+set\s+read_at\b`),
		Stored: "select count(*) from workflow_launch_task_texts t join workflow_run_launches l using (issue_key, run_id, launch) " +
			"where l.session = '$taskSession' and t.read_at is not null",
	},
})
