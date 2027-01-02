D=packages/envoy/internal/dispatch
A=$D/api
cat $TMPDIR/st/b3tests.txt
printf '%s\n' .dispatch/architecture/dispatch-{api,doctext,lib,refs}.md packages/envoy/checks/subject-order/depguard.yml packages/envoy/dispatchbody/dispatchbody.go packages/envoy/going/eval/write.go packages/envoy/cmd/dispatch-seed/write_items.go \
 $D/doctext/{BUILD.bazel,texts.go,texts_test.go} $D/itemblocks/{BUILD.bazel,split.go,bounds.go} $D/pmdoc/{parse.go,parse_nul_test.go,small_text_cases_test.go,pmdoctest/lone_cr.go} $D/text/smalltextcases/cases.go $D/text/testdata/cases/small-texts.json \
 $D/refs/{BUILD.bazel,item_blocks.go,reply_blocks.go,rebuild.go} $D/docs/{service.go,refs_transaction_schema.go} \
 $A/core/{server.go,deps_documents.go,handler_errors.go,write_queue.go} $A/documents/deps_documents.go $A/core/conversationkit/{BUILD.bazel,comment_create.go,issue_comment.go,messages.go,reply_blocks.go} $A/core/legionkit/task_dependent_notices.go $A/asks/ask_rewrite.go \
 $A/conversations/{broadcasts,comment_actions,comment_delivery_reply,messages,system_message,message_corrections,message_delivery}.go $A/issues/{BUILD.bazel,issue_state_v2.go,notice_comments.go,workflow_reports.go} \
 $A/apitest/{BUILD.bazel,testserver_documents.go,testserver/testserver_documents.go} $A/tests/conversations/{BUILD.bazel,text_codec_test.go}
cd $TMPDIR/b3 && printf '%s\n' $D/itemblocks/*_test.go
