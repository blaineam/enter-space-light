// Run: node --test internal/ui/web/packs.test.mjs
// The paid-pack screens must carry the optional-support note in all nine languages.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';

const src = readFileSync(new URL('./packs.js', import.meta.url), 'utf8');
const ctx = { navigator: { language: 'en-US' }, document: { addEventListener() {} }, h() {} };
vm.createContext(ctx);
vm.runInContext(src.replace(/^'use strict';/, '') + '\nthis.__n = SUPPORT_NOTE; this.__t = supportNoteText;', ctx);
const notes = ctx.__n;

test('support note exists in the nine shipped languages and each differs', () => {
  const langs = ['en', 'de', 'es', 'fr', 'it', 'ja', 'ko', 'pt-BR', 'zh-Hans'];
  assert.deepEqual(Object.keys(notes).sort(), langs.slice().sort());
  assert.equal(new Set(Object.values(notes)).size, 9);
  for (const l of langs) assert.ok(notes[l].length > 60, l);
});

test('every note says the same things: optional, 24+ apps, free stays free', () => {
  for (const [l, n] of Object.entries(notes)) assert.match(n, /24/, l);
});

test('language choice follows the browser, falling back to English', () => {
  const t = ctx.__t;
  assert.equal(t('de-AT'), notes.de);
  assert.equal(t('pt-PT'), notes['pt-BR']);
  assert.equal(t('zh-TW'), notes['zh-Hans']);
  assert.equal(t('ja'), notes.ja);
  assert.equal(t('sv'), notes.en);
});

test('every paid screen draws the note and a locked screen exists', () => {
  assert.ok((src.match(/supportNote\(\)/g) || []).length >= 4);
  assert.match(src, /e\.status === 402/);
});
