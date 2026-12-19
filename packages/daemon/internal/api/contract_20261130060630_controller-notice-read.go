package api

// 20261130060630 controller-notice-read: the project's controller
// reads back a notice the daemon published to it: `POST /legion/v1/controller/notice` takes
// `api.ControllerNoticeRequest` (`grantId`, `key`, the outbox key a controller notice's Envoy
// delivery names, `legion-outbox:<id>` as this entry made it; `legion-outbox:<id>:<created_at>`,
// the row's created_at in integer microseconds since the epoch, once the key names it, INFRA-7852)
// and answers `api.ControllerNoticeResponse`: `issue`, the
// notice row's issue, a project key for a notice of no one issue, and `notice`, the payload the
// publish carried, whole (`origin`, `class`, `key` and the notice's own fields). It takes a
// controller grant alone (`403 CONTROLLER_REQUIRED`) and an outbox key (`400 INVALID_KEY`); a key
// under which this daemon's project published no notice to its controller within 72 hours
// (store.PublishedControllerNoticeRetention, Envoy's stream retention) is `404 NOTICE_NOT_FOUND`,
// another project's row in a shared store included, and so is a key naming the row's id with
// another created_at. The outbox records each controller notice
// before each publish (store.RetainControllerNotice), since its row is
// gone once published. Why: the listener stamps every publish that names no source session
// `agent`, so a delivery that looks like the daemon's proves nothing, and the controller's plugin
// shows its session only the notice this route answers. The answer arrived whole with its route,
// so no contract below this entry records it, and shapeAnswer serves it as written
// (`identityAnswers`); the plugin reads both fields (`LEGION_ANSWER_READS`). A plugin below this
// entry calls no such route, and a plugin at or above it reads a daemon that states a lower
// contract, or answers the route with the catch-all `404`, as one that serves no read-back. No
// other route, request, key or value moves.
const controllerNoticeReadContract = 20261130060630

func init() {
	registerEntry(contractEntry{
		id: controllerNoticeReadContract, slug: "controller-notice-read",
		answers: []Answer{
			{ID: AnswerControllerNotice, Routes: []string{"POST /legion/v1/controller/notice"}, Since: controllerNoticeReadContract},
		},
		identityAnswers: []AnswerID{AnswerControllerNotice},
	})
}

// AnswerControllerNotice is the controller notice read-back's answer (ControllerNoticeResponse).
const AnswerControllerNotice AnswerID = "controller-notice"
