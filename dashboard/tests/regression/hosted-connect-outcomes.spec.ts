import { test, expect } from "@playwright/test";

test("Hosted Connect ownership errors give preservation guidance", async ({ page }) => {
  await page.goto("/connect/youtube?connect_status=error&reason=account_ownership_conflict");
  await expect(page.getByRole("heading", { name: "Account already connected" })).toBeVisible();
  await expect(page.getByText(/Your existing connection and post history are unchanged/)).toBeVisible();
  await expect(page.getByText(/Use a separate unassigned social account/)).toBeVisible();
});

test("Hosted Connect success and cancellation remain available", async ({ page }) => {
  await page.goto("/connect/youtube?connect_status=success");
  await expect(page.getByRole("heading", { name: /connected/i })).toBeVisible();
  await page.goto("/connect/youtube?connect_status=cancelled");
  await expect(page.getByRole("heading", { name: "Connection cancelled" })).toBeVisible();
});
