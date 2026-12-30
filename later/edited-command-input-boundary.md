## Edited-command proof input

D `efafa944` and main `af9db9a9` reject `PATCH /api/v{1,2}/messages/{id}` for a direct message with `409 NOT_AN_ISSUE_MESSAGE` (`message_corrections.go:51`). The take path accepts only that direct-message shape (`issue_key` absent).
The requested host branch therefore cannot be reached through that editing endpoint in this rig.

The fixture will use the existing correction-fixture method: update only `body` and `edited_at` in the run's isolated Dispatch test database, then observe the real Dispatch acceptance answer.
It will record original frame words, changed stored words and the actual answer.
This is a controlled corrected-input proof of the host, not proof that a person or the editing API changed the message.
No accepted status, transcript row or completion is written by the driver.

Please confirm that this input method serves the edited-command host check in [the E repair decision](dispatch://INFRA-8612/comment/1d588f55-36e9-4511-a801-34b2bd6c57d8).
The ordinary-command and accepted plain-message runs do not depend on this question.
