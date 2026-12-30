from pathlib import Path
T = Path('/legion/scratch/tmp/tester/later')
rows = {
 'c-pod-held.txt': [
  'handled/before-effect', 'handled/effect-before-record', 'handled/record-before-answer',
  'handled/message-kinds', 'handled/side-question', 'handled/shell-command',
  'conformance/read-failure',
 ],
 'c-pod-plain.txt': [
  'handled/after-answer', 'handled/answer-behind-a-proxy',
  'follows/restart-backlog', 'follows/new-session', 'follows/session-switch',
  'follows/role-kept', 'follows/role-moved', 'follows/role-released',
  'follows/two-sessions', 'stop/still-in-envoy',
 ],
 'c-pod-rollback.txt': ['rollback/new-old-new'],
 'c-pod-receipt.txt': ['receipt-time/requested-save'],
 'e-pod-held.txt': [
  'handled/before-effect', 'handled/effect-before-record', 'handled/record-before-answer',
  'handled/message-kinds', 'handled/side-question', 'handled/nats-restore',
  'conformance/read-failure', 'conformance/replacement-fence', 'conformance/queue-operation-only',
  'lost-record/quoted-native-line', 'lost-record/old-pod-saves',
 ],
 'e-pod-plain.txt': [
  'handled/after-answer', 'handled/answer-behind-a-proxy',
  'lost-record/record-deleted',
  'follows/restart-backlog', 'follows/new-session', 'upgrade/keeper-blank-line',
  'stop/still-in-envoy-by-bridge',
 ],
 'e-pod-base.txt': ['lost-record/unseen-post', 'upgrade/cut-command', 'rollback/new-old-new'],
 'e-pod-receipt.txt': ['receipt-time/requested-save'],
}
for name, cases in rows.items():
 assert len(cases)==len(set(cases))
 (T/name).write_text('\n'.join(cases)+'\n')
 print(name,len(cases),'schedules')
