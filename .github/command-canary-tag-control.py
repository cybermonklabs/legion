import io
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / '.github/scripts'))
import release_canary_test as cases

name = 'test_writer_never_tags_and_only_emits_image_after_exact_registry_readback'
parse = cases.yaml.safe_load


def inject_tag_write(text):
    workflow = parse(text)
    steps = workflow['jobs']['publish_test_images']['steps']
    step, = (step for step in steps if step.get('id') == 'canary_publish')
    copy = 'skopeo copy --all --preserve-digests "$source" "docker://$image"'
    assert step['run'].count(copy) == 1
    step['run'] = step['run'].replace(
        copy, copy + '\ndocker buildx imagetools create --tag ghcr.io/example/legion/envoy:test-control "$image"'
    )
    return workflow


with patch.object(cases.yaml, 'safe_load', side_effect=inject_tag_write):
    mutated = unittest.TextTestRunner(stream=io.StringIO()).run(cases.ReleaseCanaryTest(name))
assert mutated.testsRun == 1 and not mutated.errors and len(mutated.failures) == 1, mutated
assert '51 != 0' in mutated.failures[0][1], mutated.failures[0][1]
print('Negative control: fixture rejected one injected tag command (exit 51)')
original = unittest.TextTestRunner(verbosity=2).run(cases.ReleaseCanaryTest(name))
assert original.testsRun == 1 and original.wasSuccessful(), original
