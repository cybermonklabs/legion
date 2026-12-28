from pathlib import Path
import sys
from unittest.mock import patch

import yaml

root = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(root / '.github/scripts'))
import release_workflows_test as evaluator

release = yaml.safe_load((root / '.github/workflows/release.yaml').read_text())['jobs']
listener = yaml.safe_load((root / '.github/workflows/release-envoy-listener.yaml').read_text())['jobs']
evaluate = evaluator.evaluate


def starts_with(node, context, successful, cancelled):
    if node[:2] == ('call', 'startswith'):
        value, prefix = (evaluate(arg, context, successful, cancelled) for arg in node[2])
        return str(value).casefold().startswith(str(prefix).casefold())
    return evaluate(node, context, successful, cancelled)


def runs(obj, ctx, *, successful=True, cancelled=False):
    explicit, result = evaluator.eval_expr(obj.get('if', 'true'), ctx, successful=successful, cancelled=cancelled)
    return bool(result) and (explicit or successful)


candidate = 'a' * 40
preview_title = 'Command worker preview · ' + candidate
ordinary_title = 'Test images · ' + candidate
run = {
    'path': '.github/workflows/release.yaml', 'conclusion': 'success',
    'head_repository': {'full_name': 'example/legion'}, 'head_branch': 'main', 'event': 'workflow_dispatch',
}
verify = listener['check_command_worker_canary']
writer = listener['publish_test_images']
receipt = listener['record_command_worker_canary']
ordinary_step, = [step for step in writer['steps'] if step.get('name') == 'Publish only commit-tagged test images']
preview_step, = [step for step in writer['steps'] if step.get('id') == 'canary_publish']


def receiver(title, verified, **fields):
    return {
        'github': {'event_name': 'workflow_run', 'repository': 'example/legion',
                   'event': {'workflow_run': run | {'display_title': title} | fields}},
        'needs': {'check_command_worker_canary': {'result': verified}, 'publish_test_images': {
            'result': 'success', 'outputs': {'canary_image': 'fixture-digest' if verified == 'success' else ''},
        }},
    }


with patch.object(evaluator, 'evaluate', side_effect=starts_with):
    for changed in ({'path': '.github/workflows/other.yaml'}, {'conclusion': 'failure'}, {'head_branch': 'branch'},
                    {'head_repository': {'full_name': 'fork/legion'}}, {'event': 'push'}):
        context = receiver(preview_title, 'success', **changed)
        assert not runs(verify, context) and not runs(writer, context), changed
    for result in ('skipped', 'failure', 'cancelled'):
        assert not runs(writer, receiver(preview_title, result), successful=False), result
    assert not runs(writer, receiver(preview_title, 'success'), cancelled=True)
    assert not runs(receipt, receiver(ordinary_title, 'skipped'), successful=False)
    print('Negative routing controls: wrong workflow, conclusion, branch, repository or event, missing approval and cancellation')

    for mode in (False, True):
        producer = {'github': {'event_name': 'workflow_dispatch'}, 'inputs': {'command_worker_canary': mode}}
        assert runs(release['image_source'], producer, successful=False) != mode
        assert runs(release['command_worker_canary'], producer) == mode
    preview = receiver(preview_title, 'success')
    assert runs(verify, preview) and runs(writer, preview) and runs(receipt, preview)
    assert runs(preview_step, preview) and not runs(ordinary_step, preview)
    normal = receiver(ordinary_title, 'skipped')
    assert not runs(verify, normal) and runs(writer, normal, successful=False)
    assert not runs(preview_step, normal) and runs(ordinary_step, normal)
    print('Positive routing controls: ordinary dispatch reaches commit-tagged writes, preview reaches only digest writes and receipt')
