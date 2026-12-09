# Separate live Instagram regression from interactive OAuth acceptance

Approved design: scheduled read/publish checks exercise the pinned ordinary account against Meta without requiring a recently repeated human OAuth flow. Fresh full OAuth and trusted receipt validation remain explicit manual acceptance modes. Real identity, role attestation, provider errors, publishing intent guards and media readback still fail closed.

1. Add a workflow behavior regression covering read, publish, oauth and oauth-evidence mode routing; verify it fails on the original workflow.
2. Make receipt validation manual-only; expose oauth-evidence as an explicit input while retaining full oauth mode and all live checks.
3. Update operating documentation to distinguish provider health from onboarding acceptance, including artifact expiry.
4. Run Node/Python behavioral tests and workflow validation, independent review, then exact-head CI/Preview and live production read acceptance through the authorized hotfix release flow. Do not publish duplicate canary posts.
