import { expect, test, type Locator, type Page } from "@playwright/test";

test.describe.configure({ mode: "serial" });

const editorLoadTimeout = 20_000;

async function firstVisibleLineNumber(row: Locator) {
  return row.evaluate((element) => {
    const editor = element.querySelector(".monaco-editor");
    const editorRect = editor?.getBoundingClientRect();
    if (!editorRect) return null;

    const lineNumbers = [...element.querySelectorAll(".line-numbers")]
      .map((node) => {
        const rect = node.getBoundingClientRect();
        return {
          text: node.textContent?.trim() || null,
          top: rect.top,
          bottom: rect.bottom,
          height: rect.height,
        };
      })
      .filter((line) => (
        line.text
        && line.height > 0
        && line.bottom > editorRect.top + 1
        && line.top < editorRect.bottom - 1
      ))
      .sort((a, b) => a.top - b.top);

    return lineNumbers[0]?.text ?? null;
  });
}

async function scrollResponse(page: Page, row: Locator) {
  const editor = row.locator(".monaco-editor").first();
  // Visible elements may still be below the viewport after opening details.
  // Keep wheel coordinates inside the editor rather than scrolling the page.
  await editor.scrollIntoViewIfNeeded();
  await expect(editor).toBeInViewport({ ratio: 0.99 });
  const box = await editor.boundingBox();
  expect(box).not.toBeNull();
  const viewport = page.viewportSize();
  expect(viewport).not.toBeNull();
  expect(box!.y + box!.height / 2).toBeGreaterThan(0);
  expect(box!.y + box!.height / 2).toBeLessThan(viewport!.height);

  await page.mouse.move(box!.x + box!.width / 2, box!.y + box!.height / 2);
  await page.mouse.wheel(0, 700);
}

test("CLI reference response returns to the first line when reopened", async ({ page }) => {
  await page.goto("/docs/cli/reference", { waitUntil: "domcontentloaded" });

  const row = page.locator("details.cli-command-row", { hasText: "auth login --setup-token" }).first();
  await row.locator("summary").click();
  await expect(row.locator(".monaco-editor").first()).toBeVisible({ timeout: editorLoadTimeout });

  await expect.poll(() => firstVisibleLineNumber(row)).toBe("1");

  await scrollResponse(page, row);
  await expect.poll(() => firstVisibleLineNumber(row)).not.toBe("1");

  await row.locator("summary").click();
  await expect(row).not.toHaveAttribute("open", "");

  await row.locator("summary").click();
  await expect(row.locator(".monaco-editor").first()).toBeVisible({ timeout: editorLoadTimeout });

  await expect.poll(() => firstVisibleLineNumber(row)).toBe("1");
});

test("CLI reference response editor mounts only while the command is open", async ({ page }) => {
  await page.goto("/docs/cli/reference", { waitUntil: "domcontentloaded" });

  const setupRow = page.locator("details.cli-command-row", { hasText: "auth login --setup-token" }).first();
  await setupRow.locator("summary").click();
  await expect(setupRow.locator(".monaco-editor").first()).toBeVisible({ timeout: editorLoadTimeout });
  await setupRow.locator("summary").click();
  await expect(setupRow).not.toHaveAttribute("open", "");

  const row = page.locator("details.cli-command-row", { hasText: "auth list" }).first();
  await expect(row).not.toHaveAttribute("open", "");
  await expect(row.locator(".monaco-editor")).toHaveCount(0);

  await row.locator("summary").click();
  await expect(row.locator(".monaco-editor").first()).toBeVisible({ timeout: editorLoadTimeout });
  await expect.poll(() => firstVisibleLineNumber(row)).toBe("1");

  await row.locator("summary").click();
  await expect(row).not.toHaveAttribute("open", "");
  await expect(row.locator(".monaco-editor")).toHaveCount(0);
});
