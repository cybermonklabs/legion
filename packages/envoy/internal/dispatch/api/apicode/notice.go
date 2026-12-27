package apicode

import "net/http"

var (
	NoticeDaemonRequired         = v2Only("NOTICE_DAEMON_REQUIRED", http.StatusForbidden)
	NoticeArtifactRefusalInvalid = v2Only("NOTICE_ARTIFACT_REFUSAL_INVALID", http.StatusBadRequest)
	NoticeRenderFailed           = v2Only("NOTICE_RENDER_FAILED", http.StatusInternalServerError)
	NoticeCallerNotDaemon        = Condition{"notice caller is not the proven project daemon"}
	NoticeRefusalMalformed       = Condition{"notice artifact refusal metadata is malformed"}
	NoticeRenderingFailed        = Condition{"notice rendered source still holds a delivering party or decision block"}
)
