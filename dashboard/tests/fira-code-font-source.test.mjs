import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

const layout = readFileSync(new URL("../src/app/layout.tsx", import.meta.url), "utf8");

test("Fira Code builds from a bundled font while preserving its public CSS contract", () => {
  const options = layout.match(/const firaCode = localFont\(\{([\s\S]*?)\}\);/)?.[1];
  assert.ok(options, "Fira Code must use next/font/local to avoid Google font URL parsing during builds");
  assert.match(layout, /import localFont from ["']next\/font\/local["']/);
  assert.doesNotMatch(layout, /\bFira_Code\b/);
  assert.match(options, /variable: ["']--font-fira-code["']/);
  assert.match(options, /weight: ["']400 500["']/);
  assert.match(options, /src: ["']\.\/fonts\/FiraCode\.woff2["']/);
  assert.match(layout, /firaCode\.variable/);
});

test("bundled Fira Code includes the compressed font and redistribution license", () => {
  const font = readFileSync(new URL("../src/app/fonts/FiraCode.woff2", import.meta.url));
  assert.equal(font.subarray(0, 4).toString("ascii"), "wOF2");
  assert.ok(font.length > 1000, "font must contain actual glyph data");
  const license = readFileSync(new URL("../src/app/fonts/FiraCode-OFL.txt", import.meta.url), "utf8");
  assert.match(license, /SIL OPEN FONT LICENSE/);
  const provenance = readFileSync(new URL("../src/app/fonts/README.md", import.meta.url), "utf8");
  assert.match(provenance, /google\/fonts\/blob\/[a-f0-9]{40}\/ofl\/firacode/);
});
