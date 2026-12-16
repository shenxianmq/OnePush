package top.onepush.android

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.app.job.JobInfo
import android.app.job.JobParameters
import android.app.job.JobScheduler
import android.app.job.JobService
import android.content.BroadcastReceiver
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.os.Build

internal val Context.onePrefs get() = getSharedPreferences("one", Context.MODE_PRIVATE)
internal val Context.manager get() = getSystemService(NotificationManager::class.java)
internal fun Context.notificationsAllowed() = manager.areNotificationsEnabled()
internal fun Context.pushEnabled() = onePrefs.getBoolean("push", false) && onePrefs.contains("cookie") && notificationsAllowed()

private const val CATCH_UP = 1

internal fun Context.startPush() {
    getSystemService(JobScheduler::class.java).cancel(CATCH_UP)
    startForegroundService(Intent(this, PushForegroundService::class.java))
}

internal fun Context.stopPush() {
    getSystemService(JobScheduler::class.java).cancel(CATCH_UP)
    stopService(Intent(this, PushForegroundService::class.java))
}

// Android 15 disallows dataSync at boot and caps its time in the background.
private fun Context.scheduleCatchUp() {
    val job = JobInfo.Builder(CATCH_UP, ComponentName(this, CatchUpJob::class.java))
        .setRequiredNetworkType(JobInfo.NETWORK_TYPE_ANY)
        .setPeriodic(15 * 60_000L)
        .build()
    getSystemService(JobScheduler::class.java).schedule(job)
}

class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action != Intent.ACTION_BOOT_COMPLETED || !context.pushEnabled()) return
        if (Build.VERSION.SDK_INT >= 35) context.scheduleCatchUp() else context.startPush()
    }
}

class PushForegroundService : Service() {
    private var feed: PushFeed? = null

    override fun onBind(intent: Intent?) = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (!pushEnabled()) {
            stopSelf()
            return START_NOT_STICKY
        }
        if (feed != null) return START_STICKY
        val channel = NotificationChannel("service", "推送服务", NotificationManager.IMPORTANCE_MIN).apply {
            setSound(null, null)
            setShowBadge(false)
        }
        manager.createNotificationChannel(channel)
        val open = PendingIntent.getActivity(this, 0, Intent(this, MainActivity::class.java), PendingIntent.FLAG_IMMUTABLE)
        startForeground(1, Notification.Builder(this, channel.id)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle("One 推送服务运行中")
            .setContentIntent(open)
            .setOngoing(true)
            .build())
        feed = PushFeed(this).also { it.start(stream = true) { stopSelf() } }
        return START_STICKY
    }

    override fun onTimeout(startId: Int, fgsType: Int) {
        if (pushEnabled()) scheduleCatchUp()
        stopSelf()
    }

    override fun onDestroy() {
        feed?.close()
        super.onDestroy()
    }
}

class CatchUpJob : JobService() {
    private var feed: PushFeed? = null

    override fun onStartJob(params: JobParameters): Boolean {
        if (!pushEnabled()) return false
        feed = PushFeed(this).also { it.start(stream = false) { jobFinished(params, false) } }
        return true
    }

    override fun onStopJob(params: JobParameters): Boolean {
        feed?.close()
        return true
    }
}
