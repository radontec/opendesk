import { useMutation, useQuery } from "@tanstack/react-query";
import { ShieldCheck } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { EmailFrame } from "@/components/tickets/detail/EmailFrame";
import { sanitizeEmailHtml } from "@/lib/sanitize";
import { Button } from "@/components/ui/button";
import { Dialog } from "@/components/ui/dialog";
import { toast } from "@/components/ui/toast";
import { Tooltip } from "@/components/ui/tooltip";
import { api } from "@/lib/api/endpoints";
import { bytes } from "@/lib/format";
import { q, qk } from "@/lib/queries";

// Review the saved version, including recipients hidden in the collapsed composer.
export function DraftApproval({ id, version, threadId }: { id: string; version: string; threadId: string }) {
  const { t } = useTranslation("collab");
  const [open, setOpen] = useState(false);
  const { data: keys } = useQuery({
    queryKey: [...qk.collab, "send-keys", id, version],
    queryFn: () => api.collab.drafts.sendKeys(id),
    retry: false,
  });
  const { data: draft, isLoading } = useQuery({
    ...q.mailThread(threadId),
    enabled: open,
    select: (detail) => detail.messages.find((m) => m.draft && m.id === id && m.draft_version === version),
  });
  const approve = useMutation({
    mutationFn: (key: string) => api.collab.drafts.approveSend(id, version, key),
    onSuccess: () => {
      setOpen(false);
      toast.success(t("composer.approved"));
    },
    onError: (e) => toast.error(e, t("composer.approvalFailed")),
  });
  if (!keys?.length) return null;
  return (
    <>
      <Tooltip content={t("composer.reviewSend")}>
        <Button type="button" variant="ghost" size="sm" square aria-label={t("composer.reviewSend")} onClick={() => setOpen(true)} icon={<ShieldCheck className="size-4" />} />
      </Tooltip>
      {open && (
        <Dialog open onOpenChange={setOpen} title={t("composer.reviewSend")} description={t("composer.approvalHint")}>
          {draft ? (
            <div className="flex flex-col gap-3 break-words pb-3 text-[13px]" data-ph-mask>
              <div>
                <div>{t("composer.from")} · {draft.from.email}</div>
                {(["to", "cc", "bcc"] as const).map((field) => draft[field].length > 0 && (
                  <div key={field}>{t(`composer.${field}`)} · {draft[field].map((addr) => addr.email).join(", ")}</div>
                ))}
                <div>{t("composer.subject")} · {draft.subject}</div>
              </div>
              <div className="border-y border-line py-2">
                {draft.body_html ? (
                  <EmailFrame themed title={t("thread.emailContent")} html={sanitizeEmailHtml(draft.body_html, { blockRemoteImages: true }).html} />
                ) : <p className="whitespace-pre-wrap">{draft.body_text}</p>}
              </div>
              {draft.attachments.map((file) => (
                <a key={file.id} className="underline" href={file.url} target="_blank" rel="noreferrer">{file.filename} · {bytes(file.size)}</a>
              ))}
              {keys.map((key) => (
                <Button key={key.id} type="button" variant="primary" disabled={approve.isPending} onClick={() => approve.mutate(key.id)}>
                  {t("composer.approveKey", { key: `${key.name} (${key.prefix}…)` })}
                </Button>
              ))}
            </div>
          ) : isLoading ? null : <p className="pb-3 text-sm text-fg-3">{t("composer.draftChanged")}</p>}
        </Dialog>
      )}
    </>
  );
}
